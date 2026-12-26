package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools/records"
)

// 工作上下文属于一个成员在一个场景中的连续理解；断点属于某次未完行动。
// 前者在行动结束后保留，后者仍按原来的幂等执行规则删除。
type workingContext struct {
	Pressure windowPressure
	Seen     int64
	Messages []ChatMessage
}

func (s *Store) loadWorkingContext(room, member string) (workingContext, error) {
	var result workingContext
	var raw, pressure string
	err := s.db.QueryRow(`SELECT seen,messages,window_pressure FROM working_contexts WHERE conversation_id=? AND member_id=?`, room, member).Scan(&result.Seen, &raw, &pressure)
	if err == sql.ErrNoRows {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if err = json.Unmarshal([]byte(pressure), &result.Pressure); err != nil {
		return result, err
	}
	err = json.Unmarshal([]byte(raw), &result.Messages)
	result.Messages = completedHistory(restoreSceneOrder(result.Messages))
	if room == "" {
		result.Messages = personalHistory(result.Messages)
	}
	return result, err
}

// 旧版把各房间的增量交付在个人窗口。压缩服务有时还把同批原话作为普通消息
// 附在压缩结果旁边。只认程序当时写下的原话容器，便笺、主动读取和加密项都照旧续接。
func personalHistory(history []ChatMessage) []ChatMessage {
	automatic := func(text string) bool {
		msg := ChatMessage{Role: "user", Content: text}
		_, _, delivered := messageBlock(msg)
		return delivered || strings.HasPrefix(text, archivedChatPrefix)
	}
	kept := make([]ChatMessage, 0, len(history))
	for _, msg := range refreshScene(history) {
		if msg.Role == "user" {
			if len(msg.ResponseItems) == 0 && automatic(msg.Content) {
				continue
			}
			if len(msg.ResponseItems) > 0 {
				msg.ResponseItems = slices.DeleteFunc(slices.Clone(msg.ResponseItems), func(raw json.RawMessage) bool {
					texts := model.LegacyUserText([]json.RawMessage{raw})
					return len(texts) == 1 && automatic(texts[0])
				})
				if len(msg.ResponseItems) == 0 && msg.Content == "" {
					continue
				}
			}
		}
		kept = append(kept, msg)
	}
	return kept
}

// 整理内容由本人撰写，程序只校验原文归属并取回选中的完整记录。
// 不设置摘要长度、保留条数或固定栏目，不把整理升级为长期人格记忆。
type organizedContext struct {
	Note                     string    `json:"note"`
	Messages                 []Message `json:"messages"`
	ToolRuns                 []ToolRun `json:"tool_runs"`
	NextExplorationMemoryIDs []string  `json:"next_exploration_memory_ids,omitempty"`
}

const actionCausePrefix = "本次行动的来由："
const organizedContextPrefix = "你为自己留下的续接上下文："
const organizedReceiptsPrefix = "整理同批已执行的行动回执："
const archivedChatPrefix = "已读聊天来源，可用 recall 按聊天和消息 ID 回读："

type organizedReceipt struct {
	Name   string `json:"name"`
	CallID string `json:"call_id"`
	Result string `json:"result"`
}

// 选回旧消息或恢复行动时，连同真人引用的作品原句一起交付；附件、表情等仍按原路径读取。
func (s *Store) contextSourceMessage(where string, args ...any) (Message, error) {
	var msg Message
	var quote, boards []byte
	err := s.db.QueryRow(`SELECT m.conversation_id,m.seq,m.id,m.author_id,m.body,coalesce((SELECT call_id FROM voice_turns WHERE message_id=m.id),0),m.reply_to,m.created_at,`+artifactQuoteColumn+`,`+boardQuotesColumn+` FROM messages m WHERE `+where, args...).Scan(&msg.ConversationID, &msg.Seq, &msg.ID, &msg.AuthorID, &msg.Body, &msg.VoiceCall, &msg.ReplyTo, &msg.CreatedAt, &quote, &boards)
	if err == nil && len(boards) > 0 {
		err = json.Unmarshal(boards, &msg.Whiteboards)
	}
	if err == nil && len(quote) > 0 {
		err = json.Unmarshal(quote, &msg.ArtifactQuote)
	}
	return msg, err
}

func (s *Store) organizeContext(c Conversation, m Member, raw string) (organizedContext, error) {
	var args records.OrganizeArgs
	result := organizedContext{}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return result, err
	}
	result.Note = args.Note
	result.NextExplorationMemoryIDs = uniqueMemoryIDs(args.NextExplorationMemoryIDs)
	for _, id := range args.MessageIDs {
		message, err := s.contextSourceMessage("m.id=? AND m.conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?)", id, m.ID)
		if err != nil {
			return result, fmt.Errorf("找不到本人参与聊天中的消息：%s", id)
		}
		result.Messages = append(result.Messages, message)
	}
	for _, id := range args.ToolIDs {
		var run ToolRun
		var arguments string
		if err := s.db.QueryRow(`SELECT id,work_id,conversation_id,member_id,name,arguments,status,result,created_at,reread_at FROM tool_runs WHERE id=? AND ((conversation_id='' AND member_id=?) OR conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?))`, id, m.ID, m.ID).Scan(&run.ID, &run.WorkID, &run.ConversationID, &run.MemberID, &run.Name, &arguments, &run.Status, &run.Result, &run.CreatedAt, &run.RereadAt); err != nil {
			return result, fmt.Errorf("找不到本人可读取的工具记录：%s", id)
		}
		if !toolResultVisibleTo(run, m.ID) {
			return result, fmt.Errorf("不能读取其他成员的私有记录：%s", id)
		}
		run.Arguments = json.RawMessage(arguments)
		run.Result = run.contextResult()
		result.ToolRuns = append(result.ToolRuns, run)
	}
	return result, nil
}

// 每次只携带一份最新现场。旧现场中的实际交付原话留下，状态、索引和
// 历史自动召回不再注入；不触碰普通聊天、模型便笺及不透明协议项目。
func refreshScene(history []ChatMessage) []ChatMessage {
	result := make([]ChatMessage, 0, len(history))
	for _, msg := range history {
		scene := sceneFields(msg)
		if scene == nil {
			result = append(result, msg)
			continue
		}
		var delivered []Message
		_ = json.Unmarshal(scene["latest_messages"], &delivered)
		if len(delivered) > 0 {
			result = appendDeliveredMessages(result, delivered)
			result[len(result)-1].PendingDelivery = msg.PendingDelivery
			result[len(result)-1].VisionRetired = msg.VisionRetired
		}
	}
	return result
}

func sceneFields(item ChatMessage) map[string]json.RawMessage {
	var scene map[string]json.RawMessage
	if item.Role == "user" && len(item.ResponseItems) == 0 && strings.HasPrefix(strings.TrimSpace(item.Content), "{") &&
		json.Unmarshal([]byte(item.Content), &scene) == nil && scene["self"] != nil && scene["trigger"] != nil && scene["time"] != nil {
		return scene
	}
	return nil
}

func appendDeliveredMessages(history []ChatMessage, delivered []Message) []ChatMessage {
	if len(delivered) == 0 {
		return history
	}
	return append(history, ChatMessage{Role: "user", Content: "已交付的聊天原文：" + asJSON(delivered)})
}

// 只在首次交付真人新消息时解析。点名正文与原话一起进入行动断点，
// 工具续接和故障恢复都沿用这次读到的内容，不重新从文件拼装。
func (s *Store) attachRequestedSkills(msg *Message) {
	if msg.AuthorID == "user" && msg.Card == nil {
		msg.RequestedSkills = s.requestedSkills(msg.Body)
	}
}

// 按消息身份核对已交付内容，既包括 steering，也包括已确认的本人发送。
// 相似文字、不同成员的相同意见仍是不同消息，不做语义去重。
func withoutDelivered(messages []Message, history []ChatMessage) []Message {
	known := contextMessages(history)
	result := make([]Message, 0, len(messages))
	for _, m := range messages {
		if body, ok := known[m.ID]; !ok || (m.VoiceCall == 0 && body != m.Body) {
			result = append(result, m)
		}
	}
	return result
}

// 压缩是已完成的工作；在下一次网络请求之前将成果交还执行层落盘。
type preparedContextKey struct{}
type savePreparedContext func([]ChatMessage) error

// 新现场追加在已完成的工具批次之后，原话与回应保持实际交错顺序。
// 待消费的 assistant 响应由恢复路径先处理，不能在未配对的调用中插入现场。
func withScene(history []ChatMessage, scene ChatMessage) []ChatMessage {
	return append(refreshScene(history), scene)
}

// 新行动和只读判断沿用同一份已完成的个人窗口。替换上次的场景指令，
// 不把另一项未执行完的断点、旧的行动来由或它的工具权限带到这次请求。
func (s *Store) startWindow(ctx context.Context, w Work, member string, history []ChatMessage, system, scene ChatMessage) []ChatMessage {
	if len(history) > 0 && history[0].Role == "system" {
		history = history[1:]
	}
	messages := withScene(append([]ChatMessage{system}, history...), scene)
	// 仅在新工作读取上一场已完成的窗口时收起网页。同一工作重入、断点恢复、
	// 未交付结果和便笺里明确选留的原文都不变。群工作自身可能没有 member_id。
	if w.ID != "" && (w.ConversationID != "" || w.Kind == "explore") {
		w.MemberID = member
		s.referencePreviousWebResults(ctx, w, messages)
	}
	return messages
}

// 行动的原始来由属于一次性交付的经历，不是每次更新现场都要重申的指令。
// 已在本批新消息里的触发原话不重复附带；旧任务仍可首次交付其真实来由。
func (e *Engine) actionInput(ctx context.Context, c Conversation, w Work, delivered []Message, history []ChatMessage, seenBefore int64) (ChatMessage, error) {
	trigger := roleWork(w)
	input := map[string]any{}
	known := contextMessages(history)
	for _, message := range delivered {
		known[message.ID] = message.Body
		if trigger.Instruction == message.Body {
			trigger.Instruction = ""
		}
	}
	// 用户改约时，当前要求与最初问题各有名字。已经在本轮原话里的正文只出现一次。
	for _, ref := range []struct{ id, field, quote string }{
		{w.SourceID, "trigger_message", "quoted_message"},
		{w.OriginalSourceID, "original_task_message", "original_task_quote"},
	} {
		if ref.id == "" || (c.ID == "" && !directedWork(w)) || (ref.field == "original_task_message" && ref.id == w.SourceID) {
			continue
		}
		source, err := e.Store.contextSourceMessage("m.id=? AND (m.conversation_id=? OR (?='' AND m.conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?)))", ref.id, c.ID, c.ID, w.MemberID)
		if err != nil && err != sql.ErrNoRows {
			return ChatMessage{}, err
		}
		if err == nil {
			// 跟聊沿用旧触发 ID 不代表重新收到原话。成员已整理掉的旧来由
			// 也不再强行带回；新到期的研究/预约仍可交付一次其任务来源。
			alreadyFollowed := w.Kind == "followup" && source.Seq <= seenBefore
			// 同一句通话先后可能读到原文与整理稿，只需要交付一次。
			if body, ok := known[source.ID]; !alreadyFollowed && (!ok || (source.VoiceCall == 0 && body != source.Body)) {
				input[ref.field] = source
				known[source.ID] = source.Body
			}
			if ref.id == w.SourceID && trigger.Instruction == source.Body {
				trigger.Instruction = ""
			}
			if _, ok := known[source.ReplyTo]; source.ReplyTo != "" && !ok && !alreadyFollowed {
				quoted, err := e.Store.contextSourceMessage("m.id=? AND m.conversation_id=?", source.ReplyTo, source.ConversationID)
				if err != nil && err != sql.ErrNoRows {
					return ChatMessage{}, err
				}
				if err == nil {
					input[ref.quote] = quoted
					known[quoted.ID] = quoted.Body
				}
			}
		}
	}
	if len(w.ContextSources) > 0 {
		// 便笺里明确选下的工具原件已经有完整正文。委托保留它的出处就够了。
		keptRuns := map[string]bool{}
		for _, item := range history {
			raw, ok := strings.CutPrefix(item.Content, organizedContextPrefix)
			if !ok || item.Role != "user" {
				continue
			}
			var selected struct {
				ToolRuns []struct{ ID string } `json:"tool_runs"`
			}
			if json.Unmarshal([]byte(raw), &selected) == nil {
				for _, run := range selected.ToolRuns {
					keptRuns[run.ID] = true
				}
			}
		}
		var materials []workMaterial
		for _, ref := range w.ContextSources {
			item, err := e.Store.workMaterial(ctx, w.MemberID, ref)
			if err == sql.ErrNoRows {
				// 过去选中的材料后来失去访问权限时，任务仍可按当前有效交代继续。
				item = workMaterial{workSourceRef: ref, Status: "当前无法读取原件"}
			} else if err != nil {
				return ChatMessage{}, err
			}
			if body, visible := known[ref.ID]; (item.Kind == "message" && visible && strings.HasPrefix(body, item.Preview)) || (item.Kind == "tool" && keptRuns[ref.ID]) {
				item.Preview = ""
			}
			materials = append(materials, item)
		}
		input["context_sources"] = materials
		trigger.ContextSources = nil
	}
	input["trigger"] = trigger
	return ChatMessage{Role: "user", Content: actionCausePrefix + asJSON(input)}, nil
}

// 正在执行的委托可能在让位期间被改约。只替换它的开场，保留已经读过的
// 对话和工具进度；末尾待消费的模型响应仍在末尾，避免重复执行写入。
func (e *Engine) refreshTaskOpening(ctx context.Context, c Conversation, w Work, history []ChatMessage, arrived []Message) ([]ChatMessage, bool, error) {
	kept := make([]ChatMessage, 0, len(history)+1)
	known := contextMessages(history)
	var old Work
	for _, msg := range history {
		fields, originals := splitActionCause(msg, known)
		var prior Work
		if fields != nil && json.Unmarshal(fields["trigger"], &prior) == nil && prior.ID == w.ID {
			old = prior
			if old.Instruction == "" && w.voiceCall == 0 {
				var source Message
				if json.Unmarshal(fields["trigger_message"], &source) == nil {
					old.Instruction = source.Body
				}
			}
			kept = appendDeliveredMessages(kept, originals)
			continue
		}
		kept = append(kept, msg)
	}
	oldInstruction := old.Instruction
	// 电话只绑定原话，没有第二份任务指令。恢复时不能把转写正文当作一次改约。
	if oldInstruction == "" && w.voiceCall == 0 {
		oldInstruction = known[old.SourceID]
	}
	changed := old.ID == "" || old.SourceID != w.SourceID || oldInstruction != w.Instruction
	cause, err := e.actionInput(ctx, c, w, arrived, kept, 0)
	if err != nil {
		return nil, false, err
	}
	cause.PendingDelivery = true
	at := len(kept)
	if at > 0 && kept[at-1].Role == "assistant" {
		at--
	}
	return slices.Insert(kept, at, cause), changed, nil
}

// 整理期间，真人刚触发的这次交流仍在进行。把实际请求和已发送的
// 回执单列到本次行动，成员无需把问题抄进便笺来保证续接。
// completedHistory 收尾时移除此块，下一轮只带成员自己选的内容。
func (s *Store) organizedChatAction(w Work, member string, selected []Message) (ChatMessage, error) {
	if w.Kind != "chat" || w.SourceID == "" || w.Instruction == "" {
		return ChatMessage{}, nil
	}
	current := map[string]any{"work_id": w.ID, "request_message_id": w.SourceID}
	if !slices.ContainsFunc(selected, func(message Message) bool {
		return message.ID == w.SourceID && message.Body == w.Instruction
	}) {
		current["initial_user_request"] = w.Instruction
	}
	rows, err := s.db.Query(`SELECT ids.value FROM tool_runs t, json_each(
 CASE WHEN json_valid(t.result) THEN coalesce(json_extract(t.result,'$.message_ids'),json_array(json_extract(t.result,'$.message_id'))) END
 ) ids WHERE t.work_id=? AND t.member_id=? AND t.status='succeeded' AND t.name IN ('send_message','send_private') AND json_extract(t.arguments,'$.reaction') IS NULL ORDER BY t.rowid, ids.key`, w.ID, member)
	if err != nil {
		return ChatMessage{}, err
	}
	defer rows.Close()
	var sent []string
	for rows.Next() {
		var id sql.NullString
		if err := rows.Scan(&id); err != nil {
			return ChatMessage{}, err
		}
		if id.Valid && id.String != "" {
			sent = append(sent, id.String)
		}
	}
	if err := rows.Err(); err != nil {
		return ChatMessage{}, err
	}
	if len(sent) > 0 {
		current["already_sent_message_ids"] = sent
	}
	return ChatMessage{Role: "user", Content: actionCausePrefix + asJSON(current), PendingDelivery: true}, nil
}

// 已完成的 outcome 属于运行记录；不把“本轮安静”等决定续接为下一轮状态。
// 仅用于已完成窗口，绝不用于待消费的断点。旧行动来由也不再充当新指令；
// 若它单独携带了原话，则把原话留下。真实任务记录仍可通过 recall 回查。
func completedHistory(history []ChatMessage) []ChatMessage {
	result := make([]ChatMessage, 0, len(history))
	known := contextMessages(history)
	for _, item := range history {
		var outcome map[string]json.RawMessage
		if item.Role == "assistant" && len(item.ToolCalls) == 0 && json.Unmarshal([]byte(item.Content), &outcome) == nil && outcome["outcome"] != nil {
			if len(item.LoadedTools) > 0 {
				// 最终决定可以退出窗口；同一次响应里已发现的能力仍可直接使用。
				result = append(result, ChatMessage{Role: "developer", NativeSource: item.NativeSource, LoadedTools: item.LoadedTools})
			}
			continue
		}
		if cause, originals := splitActionCause(item, known); cause != nil {
			result = appendDeliveredMessages(result, originals)
			continue
		}
		result = append(result, item)
	}
	result = distinctMessageSources(result, true)
	// 行动已真正收尾：本轮看过的聊天图片块与生成图回执标记退场，不再在后续轮次重复挂载像素；
	// 后续若通过新消息 reply_to 引用或 external_recall 主动回读，仍会按需重新挂载。
	for i := range result {
		if _, _, ok := messageBlock(result[i]); ok || len(generatedImageSources(result[i])) > 0 {
			result[i].VisionRetired = true
		}
	}
	return result
}

// 新窗口没有供应商的搜索记录。按原接入点归集实际发现，跳过现有窗口仍携带
// 的项目和已经撤回的能力。本地发现也按同一索引恢复，声明以当前目录为准。
func restoreDiscoveredTools(history, retained []ChatMessage, defs []ToolDefinition) []ChatMessage {
	available := map[string]bool{}
	for _, def := range defs {
		if def.Discovery != nil {
			available[def.Function.Name] = true
		}
	}
	type key struct{ source, name string }
	seen := map[key]bool{}
	skipWithdrawn := func(msg ChatMessage) {
		if msg.ToolChange != nil {
			for name, version := range msg.ToolChange.Deferred {
				if version == "" {
					seen[key{msg.NativeSource, name}] = true
				}
			}
		}
	}
	for _, msg := range retained {
		skipWithdrawn(msg)
		for _, name := range msg.LoadedTools {
			seen[key{msg.NativeSource, name}] = true
		}
	}
	var result []ChatMessage
	sourceIndex := map[string]int{}
	for _, msg := range slices.Backward(history) {
		for _, name := range msg.LoadedTools {
			id := key{msg.NativeSource, name}
			if seen[id] || !available[name] {
				continue
			}
			seen[id] = true
			i, ok := sourceIndex[msg.NativeSource]
			if !ok {
				i = len(result)
				sourceIndex[msg.NativeSource] = i
				result = append(result, ChatMessage{Role: "developer", NativeSource: msg.NativeSource})
			}
			result[i].LoadedTools = append(result[i].LoadedTools, name)
		}
		skipWithdrawn(msg)
	}
	return result
}

// 任务说明只在行动期间有效，其中的触发原话和引用则与普通聊天一样续接。
// 首次发送和收尾使用同一份原话格式，避免行动结束时才改写可复用的历史。
func splitActionCause(item ChatMessage, known map[string]string) (map[string]json.RawMessage, []Message) {
	if item.Role != "user" || len(item.ResponseItems) > 0 || !strings.HasPrefix(item.Content, actionCausePrefix) {
		return nil, nil
	}
	var cause map[string]json.RawMessage
	if json.Unmarshal([]byte(strings.TrimPrefix(item.Content, actionCausePrefix)), &cause) != nil || cause == nil {
		return nil, nil
	}
	// 单独为当前委托补的原话随委托收尾；成员主动选入便笺的原话有独立载体。
	var task Work
	if json.Unmarshal(cause["trigger"], &task) == nil && directedWork(task) {
		return cause, nil
	}
	var sources []Message
	for _, field := range []string{"quoted_message", "trigger_message"} {
		if raw, exists := cause[field]; exists {
			var source Message
			if json.Unmarshal(raw, &source) != nil {
				return nil, nil
			}
			if source.ID != "" {
				sources = append(sources, source)
				delete(cause, field)
			}
		}
	}
	var originals []Message
	for _, source := range sources {
		if body, ok := known[source.ID]; !ok || body != source.Body {
			originals = append(originals, source)
			known[source.ID] = source.Body
		}
	}
	return cause, originals
}

// 只解析程序交付的原话容器。普通文本、主动读取的工具材料和不透明压缩项目
// 不参与自动去重，避免把成员有意引用或比较的内容误当成重复通知。
func messageBlock(item ChatMessage) (string, []Message, bool) {
	if item.Role != "user" || len(item.ResponseItems) > 0 {
		return "", nil, false
	}
	for _, prefix := range []string{"已交付的聊天原文：", "接续收到的聊天原文（author_id 标明说话者）：", "真人追加的消息："} {
		if strings.HasPrefix(item.Content, prefix) {
			var messages []Message
			err := json.Unmarshal([]byte(strings.TrimPrefix(item.Content, prefix)), &messages)
			return prefix, messages, err == nil
		}
	}
	if scene := sceneFields(item); scene != nil {
		var messages []Message
		if json.Unmarshal(scene["latest_messages"], &messages) == nil {
			return "", messages, true
		}
	}
	return "", nil, false
}

type messageText struct {
	Message  string   `json:"message"`
	Messages []string `json:"messages"`
}

// 旧工作窗口的调用保留原参数，读取历史时同时认识旧单条和数组。
func (args messageText) historicalBodies() []string {
	if args.Message == "" {
		return args.Messages
	}
	return append([]string{args.Message}, args.Messages...)
}

// 发送参数只有与成功回执的消息 ID 对上才算已经交付。失败、未执行的调用
// 不能吞掉真正到达的消息；不依靠文字相似或“这是自己说的”来猜测。
func sentContextMessages(history []ChatMessage) map[string]string {
	calls, sent := map[string][]string{}, map[string]string{}
	for _, item := range history {
		for _, call := range item.ToolCalls {
			var args messageText
			if call.Function.Name == "send_message" && json.Unmarshal([]byte(call.Function.Arguments), &args) == nil {
				calls[call.ID] = args.historicalBodies()
			}
		}
		if item.Role != "tool" {
			continue
		}
		var receipt struct {
			Status string `json:"status"`
			Result struct {
				ID      string   `json:"message_id"`
				IDs     []string `json:"message_ids"`
				Message *string  `json:"message"`
			} `json:"result"`
		}
		bodies := calls[item.ToolCallID]
		if len(bodies) == 0 || json.Unmarshal([]byte(item.Content), &receipt) != nil || receipt.Status != "succeeded" {
			continue
		}
		ids := receipt.Result.IDs
		if len(ids) == 0 {
			ids = []string{receipt.Result.ID}
		}
		if len(ids) == len(bodies) && (receipt.Result.Message == nil || *receipt.Result.Message == bodies[0]) {
			for i, id := range ids {
				if id != "" {
					sent[id] = bodies[i]
				}
			}
		}
	}
	return sent
}

func contextMessages(history []ChatMessage) map[string]string {
	known := sentContextMessages(history)
	for _, item := range history {
		_, batch, ok := messageBlock(item)
		if raw, organized := strings.CutPrefix(item.Content, organizedContextPrefix); item.Role == "user" && organized {
			var selected struct{ Messages []Message }
			if json.Unmarshal([]byte(raw), &selected) == nil {
				batch, ok = selected.Messages, true
			}
		}
		if ok {
			for _, message := range batch {
				known[message.ID] = message.Body
			}
		}
	}
	return known
}

// 只减少相同正文的载体：调用参数保留原文，成功回执保留消息 ID、目的地和
// 状态。工具原始结果仍完整存于 tool_runs；原生调用项目及其配对保持原样。
func distinctMessageSources(history []ChatMessage, completed bool) []ChatMessage {
	sent := sentContextMessages(history)
	known := make(map[string]string, len(sent))
	for id, body := range sent {
		known[id] = body
	}
	result := make([]ChatMessage, 0, len(history))
	for _, item := range history {
		if item.Role == "tool" {
			var receipt, value map[string]json.RawMessage
			var id, body string
			if json.Unmarshal([]byte(item.Content), &receipt) == nil && json.Unmarshal(receipt["result"], &value) == nil {
				_ = json.Unmarshal(value["message_id"], &id)
				if expected, ok := sent[id]; json.Unmarshal(value["message"], &body) == nil && ok && expected == body {
					delete(value, "message")
					receipt["result"] = json.RawMessage(asJSON(value))
					item.Content = asJSON(receipt)
				}
			}
		}
		if prefix, batch, ok := messageBlock(item); ok {
			kept := []Message{}
			ids := []string{}
			for _, message := range batch {
				if body, exists := known[message.ID]; !exists || (message.VoiceCall == 0 && body != message.Body) {
					// 行动结束只续接原话。技能正文不进入下一次行动的常驻历史。
					if completed {
						message.RequestedSkills = nil
					}
					kept = append(kept, message)
					if message.VoiceCall == 0 {
						ids = append(ids, message.ID)
					}
					known[message.ID] = message.Body
				}
			}
			if prefix == "" {
				var scene map[string]json.RawMessage
				_ = json.Unmarshal([]byte(item.Content), &scene)
				scene["latest_messages"], scene["new_message_ids"] = json.RawMessage(asJSON(kept)), json.RawMessage(asJSON(ids))
				item.Content = asJSON(scene)
			} else if len(kept) > 0 {
				item.Content = prefix + asJSON(kept)
			} else {
				continue
			}
		}
		result = append(result, item)
	}
	return result
}

// 旧版把每批现场倒插到系统提示之后。完整保留“倒序原话块 + 对应行动来由”
// 时可以确定还原位置：最早一批放回最早行动之前，工具链及便笺不动。
// 已经压缩或缺少对应来由的窗口不猜测历史，也不为了升级清空成员的理解。
func restoreSceneOrder(history []ChatMessage) []ChatMessage {
	flat := refreshScene(history)
	start := 0
	for start < len(flat) && (flat[start].Role == "system" || flat[start].Role == "developer") {
		start++
	}
	end := start
	previous := int64(0)
	for end < len(flat) {
		prefix, batch, ok := messageBlock(flat[end])
		if !ok || prefix != "已交付的聊天原文：" || len(batch) == 0 {
			break
		}
		if batch[0].Seq <= 0 || (end > start && batch[len(batch)-1].Seq >= previous) {
			return history
		}
		previous = batch[0].Seq
		end++
	}
	if end-start < 2 {
		return history
	}
	causes := 0
	for _, item := range flat[end:] {
		if item.Role == "user" && len(item.ResponseItems) == 0 && strings.HasPrefix(item.Content, actionCausePrefix) {
			causes++
		}
	}
	// 更早版本的首轮只有原话与工具链，尚未引入独立“行动来由”。这种形状
	// 多出最早的一批原话，先放回首个 assistant 之前，再配对后续行动。
	initial := 0
	if end < len(flat) && flat[end].Role == "assistant" {
		initial = 1
	}
	if causes+initial != end-start {
		return history
	}
	result := append([]ChatMessage{}, flat[:start]...)
	next := end - 1
	if initial == 1 {
		result = append(result, flat[next])
		next--
	}
	for _, item := range flat[end:] {
		if item.Role == "user" && len(item.ResponseItems) == 0 && strings.HasPrefix(item.Content, actionCausePrefix) {
			result = append(result, flat[next])
			next--
		}
		result = append(result, item)
	}
	return result
}
