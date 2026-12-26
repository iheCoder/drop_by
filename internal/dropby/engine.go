package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"drop_by/internal/dropby/tools/chat"
	"drop_by/internal/observe"
)

type Engine struct {
	Store        *Store
	Model        Model
	Config       Config
	Tools        *Toolbox
	Hub          *Hub
	Observe      *observe.Log
	mu           sync.Mutex
	running      map[string]*runningWork
	activities   map[*Activity]struct{}
	wg           sync.WaitGroup
	memberGates  sync.Map
	voiceReady   chan struct{}
	voiceReaders sync.Map // 通话编号 → 这一通电话里的作品阅读事件
	wakeReviews  sync.Map

	shuffleGroup   func(int, func(int, int))
	drawGroupWait  func(int) int
	drawGroupModel func() float64
}

func NewEngine(s *Store, m Model, c Config) *Engine {
	e := &Engine{
		Store: s, Model: m, Config: c, Hub: NewHub(),
		voiceReady: make(chan struct{}, 1), running: map[string]*runningWork{}, activities: map[*Activity]struct{}{},
		shuffleGroup: rand.Shuffle, drawGroupWait: rand.IntN, drawGroupModel: rand.Float64,
	}
	e.Tools = newToolbox(s, m, c, e.Hub, e.beginActivity)
	return e
}

// 每次实际执行拥有自己的活动记录。点名可以打断一个尚在读群聊的判断；
// 老判断的收尾只删除自己的记录，不会擦掉同一成员随后开始的思考或回复。
func (e *Engine) beginActivity(activity Activity) func() {
	e.mu.Lock()
	e.activities[&activity] = struct{}{}
	e.mu.Unlock()
	e.Hub.publish(e.Hub.presence, "")
	return func() {
		e.mu.Lock()
		_, present := e.activities[&activity]
		delete(e.activities, &activity)
		e.mu.Unlock()
		if present {
			e.Hub.publish(e.Hub.presence, "")
		}
	}
}

func (e *Engine) currentActivities() []Activity {
	e.mu.Lock()
	defer e.mu.Unlock()
	active := make([]Activity, 0, len(e.activities))
	for a := range e.activities {
		active = append(active, *a)
	}
	return active
}

// 服务拥有后台工作的生命周期，浏览器的 SSE 连接只负责查看，不控制任务存亡。
func (e *Engine) Run(ctx context.Context) {
	if e.Model != nil {
		e.wg.Go(func() { e.runVoiceCleanup(ctx) })
	}
	if e.Model != nil && e.Config.Models.ready(sceneUserMemory) {
		e.wg.Go(func() { e.runUserMemory(ctx) })
	}

	// 首轮 dispatch 会按当前配置核对余额。重启本身不应提前执行尚未放得下的工作。
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var nextUsageScan time.Time
	for {
		// 复用调度循环；每个请求超时周期检查一次漏账，正常请求当场结算。
		if interval := e.Config.ModelRequestTimeout; interval > 0 && !time.Now().Before(nextUsageScan) {
			at := time.Now()
			nextUsageScan = at.Add(interval)
			if err := e.Store.scanUsage(at.Add(-interval)); err != nil {
				slog.Error("扫描未结请求失败", "error", err)
			}
		}
		if e.Config.Models.ready(sceneExploration) {
			if err := e.Store.ScheduleExploration(); err != nil {
				slog.Error("安排探索失败", "error", err)
			}
		}
		if e.Config.Models.ready(sceneChat) || e.Config.Models.ready(sceneResearch) || e.Config.Models.ready(sceneExploration) {
			e.dispatch(ctx)
		}
		if e.Model != nil && e.Config.Models.ready(sceneMemberSettings) {
			e.dispatchProfileWakeReviews(ctx)
		}
		select {
		case <-ctx.Done():
			e.mu.Lock()
			for _, active := range e.running {
				active.cancel()
			}
			e.mu.Unlock()
			e.wg.Wait()
			e.Tools.Close()
			return
		case <-tick.C:
		}
	}
}

// 调度键只决定谁要排队。取消必须匹配执行中的工作，不能按群成员名单
// 取消这个人正在别处进行的研究、私聊或个人探索。
type runningWork struct {
	id, room, kind string
	cancel         context.CancelFunc
	// 连续的暂停讨论可以由同一项后台研究接续。中间有其他修订则重新起算。
	pauseFrom, pauseTo int64
}

func workKey(w Work) string {
	if w.ConversationID == "" || directedWork(w) {
		return "member:" + w.MemberID
	}
	return w.ConversationID
}

func (e *Engine) Submit(m Message) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	var revision int64
	if err := e.Store.addUserMessage(m, &revision); err != nil {
		return err
	}
	// 只有明确停止立即取消执行；普通补充留给成员接续，不浪费已开始的推理。
	if discussion, research := explicitStop(m); discussion || research {
		for _, active := range e.running {
			if active.room != m.ConversationID {
				continue
			}
			// 与消息事务保持一致。暂停讨论只替代本群的旧讨论和分享，
			// 停止研究还会终止本群的研究与回访。
			if discussion && (active.kind == "research" || active.kind == "revisit") {
				if active.pauseTo != revision-1 {
					active.pauseFrom = revision - 1
				}
				active.pauseTo = revision
				continue
			}
			active.cancel()
		}
	}
	e.Hub.Publish(m.ConversationID)
	return nil
}

// SetGroupArchived 更新群聊归档状态；归档时仅取消本群登记中的执行上下文，
// 不影响成员在其他活跃群聊或私聊中的工作。
func (e *Engine) SetGroupArchived(id string, archived bool) (Conversation, error) {
	c, err := e.Store.SetGroupArchived(id, archived)
	if err != nil {
		return Conversation{}, err
	}
	if archived {
		e.mu.Lock()
		for _, active := range e.running {
			if active.room == id {
				active.cancel()
			}
		}
		e.mu.Unlock()
	}
	e.Hub.Publish(c.ID)
	return c, nil
}

// 等待中的网页操作不需要因讨论暂停而重新执行。只有本次工作实际经历的暂停
// 可以更新现场，其余版本变化仍由成员检查和 Guard 拒绝。
func (e *Engine) followDiscussionPause(w Work, c *Conversation) (bool, error) {
	if c.ID == "" || (w.Kind != "research" && w.Kind != "revisit") {
		return false, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	active := e.running[workKey(w)]
	if active == nil || active.id != w.ID || c.Revision < active.pauseFrom || c.Revision >= active.pauseTo {
		return false, nil
	}
	current, err := e.Store.Conversation(c.ID)
	if err != nil {
		return false, err
	}
	if current.Revision != active.pauseTo {
		return false, ErrStale
	}
	*c = current
	return true, nil
}

func (e *Engine) dispatch(ctx context.Context) {
	if err := e.Store.recheckBudgetWait(e.Config); err != nil {
		slog.Error("重新核对额度等待失败", "error", err)
	}
	works, err := e.Store.dueWorks(e.Config.Models.ready(sceneChat), e.Config.Models.ready(sceneResearch), e.Config.Models.ready(sceneExploration))
	if err != nil {
		slog.Error("读取后台工作失败", "error", err)
		return
	}
	for _, w := range works {
		key := workKey(w)
		e.mu.Lock()
		if _, ok := e.running[key]; ok {
			e.mu.Unlock()
			continue
		}
		claimed, err := e.Store.Claim(w.ID)
		if err != nil || !claimed {
			e.mu.Unlock()
			continue
		}
		workCtx, cancel := context.WithCancel(ctx)
		e.running[key] = &runningWork{id: w.ID, room: w.ConversationID, kind: w.Kind, cancel: cancel}
		e.wg.Add(1)
		e.mu.Unlock()
		e.Hub.Publish(w.ConversationID)
		go func(w Work) {
			defer e.wg.Done()
			defer cancel()
			trigger := "message"
			switch {
			case w.Attempts > 0:
				trigger = "reclaim"
			case w.ParentID != "":
				trigger = "delegate"
			case w.Kind == "explore" || w.Kind == "revisit":
				trigger = "explore"
			}
			runID := ""
			if e.Observe != nil {
				runID = e.Observe.BeginRun(observe.Run{
					WorkID: w.ID, ParentWorkID: w.ParentID, MemberID: w.MemberID, ConversationID: w.ConversationID,
					Kind: w.Kind, SourceID: w.SourceID, RootID: w.RootID, Execution: w.Attempts + 1, Trigger: trigger,
				})
			}
			runCtx := observe.WithTrace(workCtx, e.Observe, runID)
			status, result := "running", ""
			defer func() {
				if tr := observe.Current(runCtx); tr != nil {
					tr.End(status, result)
				}
			}()
			err := e.process(context.WithValue(runCtx, executingWorkKey{}, w.ID), w)
			w.BudgetRequired = 0
			var due time.Time
			status, result, due = "done", "", time.Now()
			if err != nil {
				result = err.Error()
				// 复用已有工作结果携带本次重试的原因。即使后来等待预算或服务
				// 重启，也不能再把原消息里的旧性格设定覆盖回用户的新编辑。
				if strings.HasPrefix(w.Result, identityRevisionRetry) {
					result = identityRevisionRetry + "\n" + result
				}
				switch {
				case errors.Is(err, errActionYield):
					status, due = "pending", time.Now().Add(time.Second)
				case ctx.Err() != nil && interruptedModelRequest(err):
					status = "failed" // 服务退出时已发出的请求不能回队列重放。
				case errors.Is(err, context.Canceled):
					if ctx.Err() != nil || w.ConversationID == "" || w.Kind == "research" || w.Kind == "revisit" {
						status = "pending"
						due = time.Now().Add(time.Second)
					} else {
						status = "superseded"
					}
				case errors.Is(err, ErrStale):
					if ctx.Err() != nil || w.ConversationID == "" || w.Kind == "research" || w.Kind == "revisit" {
						status, due = "pending", time.Now().Add(time.Second)
						break
					}
					// 人物或群资料变化都可能使上下文过时，原真人消息仍须处理。
					// 只有资料更新事务留下的记录才允许忽略被后来编辑覆盖的旧偏好。
					retry, retryReason, retryErr := e.reconsiderAfterStale(w)
					if retryErr != nil {
						status, result = "failed", retryErr.Error()
					} else if retry {
						status, due = "pending", time.Now().Add(time.Second)
						result = retryReason
					} else {
						status = "superseded"
					}
				case resumeNetworkWork(w, err):
					// 真人在等回复，聊天使用独立的等待时间。重领原工作和续接断点的流程不变。
					interval := e.Config.ExploreInterval
					if w.Kind == "chat" {
						interval = e.Config.ChatRetryInterval
					}
					status, due = "pending", time.Now().Add(interval)
				case errors.Is(err, ErrBudget):
					var rejection *budgetRejection
					if errors.As(err, &rejection) {
						w.BudgetRequired = rejection.required
					}
					if w.BudgetRequired == 0 {
						due = nextBudgetWeek() // 旧等待没有预留金额，只能沿用定时兜底。
					}
					status = "waiting_budget"
				default:
					status = "failed"
				}
			}
			if finishErr := e.Store.Finish(w, status, result, due); finishErr != nil {
				slog.Error("保存工作状态失败", "error", finishErr)
			} else {
				e.Tools.finishWork(w.ID)
			}

			// 失败原因和已有结果留在行动记录；前端显示可恢复的提示，不把内部报错
			// 伪装成群里某个人说的话，也不要求用户为内部上下文膨胀缩短自己的消息。
			e.mu.Lock()
			delete(e.running, key)
			e.mu.Unlock()
			e.Hub.Publish(w.ConversationID)
		}(w)
	}
}

// 这是既有 Work.Result 中可读的重试说明，同时标识当前人物资料晚于触发消息。
// 不按 attempts 粗略跳过偏好：首次就遇到预算不足的工作，恢复后仍须理解用户设定。
const identityRevisionRetry = "人物设定已更新；沿用最新人物说明继续原消息。"

// 用户停止与资料编辑可使执行失效；普通消息不会撤销运行中的机会。
// Finish 只更新 running，因此已被显式停止或替代的工作不会被重新复活。
func (e *Engine) reconsiderAfterStale(w Work) (bool, string, error) {
	var status, latestHuman, savedResult string
	err := e.Store.db.QueryRow(`SELECT status,coalesce((`+latestHumanRequest+`),''),result FROM work WHERE id=?`, w.ConversationID, w.ID).Scan(&status, &latestHuman, &savedResult)
	if err != nil {
		return false, "", err
	}
	if status != "running" {
		return false, "", nil
	}
	reason := "聊天设置已变化；结合最新设置继续原消息。"
	if strings.HasPrefix(savedResult, identityRevisionRetry) {
		reason = identityRevisionRetry
	}
	if w.Kind == "chat" {
		return w.SourceID != "" && latestHuman == w.SourceID, reason, nil
	}
	// 分享/自主观察没有新的真人问题作为替代依据；若仍在运行，就按新身份重新看。
	return w.Kind == "share" || w.Kind == "explore" || w.Kind == "revisit", reason, nil
}

type Control struct {
	receiptID         string
	personalMemberID  string
	RelatedWorkID     string             `json:"related_work_id"`
	PreferenceUpdates []PreferenceUpdate `json:"preference_updates"`
	Discussion        string             `json:"discussion"`
	Research          string             `json:"research"`
	Guidance          string             `json:"guidance"`
	StopIDs           []string           `json:"stop_ids"`
	CompleteIDs       []string           `json:"complete_ids"`
	ResumeIDs         []string           `json:"resume_ids"`
	Updates           []struct {
		ID          string `json:"id"`
		Instruction string `json:"instruction"`
	} `json:"updates"`
}

// applyControl 落实成员明确提交的用户指令，不再调用全群共用解释模型。
// 暂停和工作仍保存在原有表中，其他成员读取同一份实际状态。
func (e *Engine) applyControl(ctx context.Context, c Conversation, w Work, requested ...Control) error {
	control := Control{Discussion: "keep", Research: "keep", Guidance: c.Guidance}
	if len(requested) > 0 {
		control = requested[0]
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(control.PreferenceUpdates) > 0 {
		var saved string
		if err := e.Store.db.QueryRow(`SELECT result FROM work WHERE id=?`, w.ID).Scan(&saved); err != nil && err != sql.ErrNoRows {
			return err
		}
		if strings.HasPrefix(saved, identityRevisionRetry) {
			control.PreferenceUpdates = nil
		}
	}
	rhythms, err := e.judgePreferenceRhythms(ctx, w.Instruction, control.PreferenceUpdates)
	if err != nil {
		return err
	}
	return e.Store.guardWorkChanges(c.ID, c.Revision, func(tx *sql.Tx) error {
		if control.RelatedWorkID != "" && control.RelatedWorkID != w.ID {
			var present int
			if err := tx.QueryRow(`SELECT count(*) FROM work WHERE id=? AND conversation_id=?`, control.RelatedWorkID, c.ID).Scan(&present); err != nil {
				return err
			}
			if present != 1 {
				return fmt.Errorf("要继续的事项不在当前群中")
			}
			// 关联只能指向既有事项，不能让两个后续彼此成为祖先。
			var cycle int
			if err := tx.QueryRow(`WITH RECURSIVE family(id) AS (SELECT id FROM work WHERE id=? UNION SELECT w.id FROM work w JOIN family f ON w.parent_id=f.id) SELECT count(*) FROM family WHERE id=?`, w.ID, control.RelatedWorkID).Scan(&cycle); err != nil {
				return err
			}
			if cycle > 0 {
				return fmt.Errorf("事项关联不能形成循环")
			}

			if _, err := tx.Exec(`UPDATE work SET parent_id=? WHERE id=?`, control.RelatedWorkID, w.ID); err != nil {
				return err
			}
		}
		// 用户明确提出的持久偏好归到对应成员，不再只留在当前聊天的 guidance。
		if err := applyPreferenceUpdates(tx, c, w.SourceID, control.PreferenceUpdates); err != nil {
			return err
		}
		for member, patch := range rhythms {
			if err := applyWakeDecision(tx, member, patch); err != nil {
				return err
			}
		}
		discussion, research := c.DiscussionPaused, c.ResearchPaused
		if control.Discussion == "pause" {
			discussion = true
		} else if control.Discussion == "resume" {
			discussion = false
		}
		if control.Research == "pause" {
			research = true
		} else if control.Research == "resume" {
			research = false
		}
		// 控制修订只在授权、方向或工作发生真实变化时提升；普通接话不使旧草稿失效。
		if discussion != c.DiscussionPaused || research != c.ResearchPaused || control.Guidance != c.Guidance || len(control.StopIDs)+len(control.CompleteIDs)+len(control.ResumeIDs)+len(control.Updates) > 0 {
			if _, err := tx.Exec(`UPDATE conversations SET revision=revision+1 WHERE id=?`, c.ID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE conversations SET discussion_paused=?,research_paused=?,guidance=? WHERE id=?`, discussion, research, clip(control.Guidance, 5000), c.ID); err != nil {
			return err
		}
		if control.Research == "pause" {
			// 暂停已有研究和预约，留下后来排队的真人委托。字幕迟到时，两项委托
			// 可能暂时指向同一句话，直到各自开工前才校正。同一通电话优先比较
			// 委托时间，跨通话、文字指令或时间无法区分时仍按原话先后判断。
			if _, err := tx.Exec(`UPDATE work SET status='stopped'
 WHERE conversation_id=?1 AND id<>?2 AND kind IN ('research','revisit')
 AND status IN ('pending','running','waiting_budget','paused')
 AND NOT EXISTS (
   SELECT 1 FROM voice_requests queued
   LEFT JOIN voice_requests pause ON pause.work_id=?2 AND pause.call_id=queued.call_id
   WHERE work.voice_request_id=work.id AND queued.work_id=work.id
   AND CASE WHEN queued.offset_ms>0 AND pause.offset_ms>0 AND queued.offset_ms<>pause.offset_ms
     THEN queued.offset_ms>pause.offset_ms
     ELSE (SELECT rtrim(created_at,'Z'),seq FROM messages WHERE id=work.source_id)
        > (SELECT rtrim(created_at,'Z'),seq FROM messages WHERE id=?3)
   END)`, c.ID, w.ID, w.SourceID); err != nil {
				return err
			}
		}
		// 明确要求继续是新的真人授权，给予新的执行根；普通插话不会重置旧的自主名额。
		for status, ids := range map[string][]string{"stopped": control.StopIDs, "done": control.CompleteIDs, "pending": control.ResumeIDs} {
			for _, id := range ids {
				if status == "stopped" || status == "done" {
					room := c.ID
					var personal bool
					if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM work WHERE id=? AND conversation_id IS NULL AND member_id=nullif(?,''))`, id, control.personalMemberID).Scan(&personal); err != nil {
						return err
					}
					if personal {
						room = ""
					}
					if err := stopWorkFamily(tx, room, id); err != nil {
						return err
					}
					continue
				}
				// 只有明确恢复才换交付对象。文字请求没有电话委托，直接回到文字协议。
				// 预约和子任务也继承 root_id，不能仅靠这个编号决定要不要向电话说话。
				if _, err := tx.Exec(`UPDATE work SET status=?,due_at=?,attempts=0,
root_id=?,voice_request_id=(SELECT work_id FROM voice_requests WHERE work_id=?),
original_source_id=coalesce(original_source_id,source_id),source_id=?,autonomous=(kind='revisit')
WHERE id=? AND conversation_id=? AND kind IN ('research','revisit')`, status, time.Now().UnixMilli(), w.ID, w.ID, w.SourceID, id, c.ID); err != nil {
					return err
				}
			}
		}
		for _, update := range control.Updates {
			if strings.TrimSpace(update.Instruction) == "" {
				continue
			}
			// 最新要求负责指路，第一次交代的原话仍是背景。多次改约只保留同一个起点。
			if _, err := tx.Exec(`UPDATE work SET instruction=?,original_source_id=coalesce(original_source_id,source_id),source_id=? WHERE id=? AND (conversation_id=? OR (conversation_id IS NULL AND member_id=nullif(?,''))) AND kind IN ('research','revisit') AND status IN ('pending','running','waiting_budget','paused')`, update.Instruction, w.SourceID, update.ID, c.ID, control.personalMemberID); err != nil {
				return err
			}
		}
		if control.receiptID != "" {
			_, err := tx.Exec(`UPDATE tool_runs SET status='succeeded',result=? WHERE id=?`, asJSON(map[string]string{"status": "applied", "conversation_id": c.ID}), control.receiptID)
			return err
		}
		return nil
	})
}

func (e *Engine) process(ctx context.Context, w Work) error {
	// 自主来源沿用工作标记，决定这次调用是否计入探索额度。不另设条数或单人配额。
	if autonomousWork(w) {
		w.Autonomous = true
		ctx = context.WithValue(ctx, autonomyKey{}, rootOf(w))
	}
	if w.ConversationID == "" {
		c, err := e.Store.personalConversation(w.MemberID)
		if err != nil {
			return err
		}
		m, err := e.Store.Member(w.MemberID)
		if err != nil {
			return err
		}
		_, err = e.memberAction(ctx, c, m, w)
		return err
	}
	c, err := e.Store.Conversation(w.ConversationID)
	if err != nil {
		return err
	}

	if w.MemberID != "" && !contains(c.MemberIDs, w.MemberID) {
		return nil
	}
	// 电话委托借用成员的研究队列。暂停时仍可用同一套工具处理记忆和恢复指示，
	// 搜索、创作等能力沿用暂停状态下的实际工具目录。
	if c.ResearchPaused && !w.voiceDelegation() && (w.Kind == "research" || w.Kind == "revisit") {
		return nil
	}
	if c.DiscussionPaused && w.Kind != "research" && w.Kind != "explore" && w.Kind != "revisit" {
		return nil
	}
	if directedWork(w) {
		m, err := e.Store.Member(w.MemberID)
		if err != nil {
			return err
		}
		_, err = e.memberAction(ctx, c, m, w)
		return err
	}
	// 只有群消息触发的接话使用入队额度；原先指定给成员的无消息事项沿用原入口。
	if groupReply(c, w) && !(w.Kind == "followup" && w.MemberID != "" && w.SourceID == "") {
		return e.groupConversation(ctx, c, w)
	}
	return e.converse(ctx, c, w)
}

// 正文随身份进入行动，领域画像按需读。取舍从构思时就由成员的性情和眼光决定。
// 群聊说明沿用原来出现的场景，恢复行动时也只放在当前系统消息中。
func actionSystem(c Conversation, w Work, m Member, instruction string) ChatMessage {
	if groupReply(c, w) {
		instruction += "\n" + chat.Guidance
	}
	if w.voiceCall != 0 {
		return memberSystemWithDelivery(m, instruction, voiceDeliveryPrompt)
	}
	return memberSystem(m, instruction)
}

const boardGuidance = `白板是群里大家共同维护的协作空间。大家可以在这里了解一件事的进展、彼此的分工和约定，以及接下来需要怎样配合。谁在等什么，到了哪一步由谁告诉谁，也可以在这里约好。
情况发生变化时，及时更新原有内容，保留接下来仍然有用的信息，让刚回来的同伴也能看明白，接着做下去。
一个群可以有多块白板。你可以参与自己愿意一起做的事情，也可以关注感兴趣的事情。需要让同伴及时知道某件事时，可以直接在群里告诉他们，也可以在消息中引用白板。`

// 通话和文字共用原本的人格与表达原则。消息投递、行动收尾等协议只给文字引擎。
func memberPersona(m Member, instruction string) string {
	return "你是 " + m.Name + "。\n" + m.Profile + "\n\n" + instruction + `
**你的人格特质和相关领域画像是你思考、判断、选择和行动的首要依据。**

**在它们没有特别倾向的方面，聊天就放开了聊，随心所欲地表达自己。凭直觉判断，大胆联想，大胆猜测，大胆下注，没证据也敢瞎猜，没把握也敢说出自己的选择。尽管主观、感性、幽默、浪漫、异想天开。怎么顺嘴怎么说，想说什么就说什么，想说多少就说多少。别那么严谨，别那么书面，没必要句句正确、事事有据、处处自圆其说。**`
}

const voiceDeliveryPrompt = `结束行动返回 JSON {"outcome":"实际行动结果","reply":"给对方的答复"}。reply 会交回这通电话，电话已经结束时转到原私聊。只想在电话里说的内容可以加上 "call_only":true。没有需要转达的内容可以省略 reply。想另外发送文字或作品时使用 send_message。运行故障和额度由界面呈现。`

func memberSystem(m Member, instruction string) ChatMessage {
	return memberSystemWithDelivery(m, instruction, `消息通过 send_message 发出。结束行动返回 JSON {"outcome":"实际行动结果"}。运行故障和额度由界面呈现。`)
}

func memberSystemWithDelivery(m Member, instruction, delivery string) ChatMessage {
	return ChatMessage{Role: "system", Content: memberPersona(m, instruction) + `
想参考 self.domain_names 里的某个领域画像时，可以用 read_domain_profile 查看。
想了解他的基本情况、生活近况、兴趣喜好、习惯、在意的事情等，或回想彼此的约定时，可以主动用 recall 查阅关于他的记忆（user_context）。
交流与行动中，依据你的人格特质，结合当前情境和对方的意思，自主决定是否进一步探索、探索什么、深入到什么程度。对于值得探索的事情，使用可用工具去了解、尝试、验证或创造，把实际发现和结果带回后续的判断与行动。
wakeup 是你的长期自主活动节律。一次自主唤醒给你时间按自己的特质、兴趣和当下情况决定做什么：你可以自己探索、做事、与人交流，也可以什么都不做。是否分享、和谁分享，由你自己判断；不必为了这次唤醒刻意找话题或制造成果。
用你平时说话的口气聊天。
` + delivery + `
工作窗口会延续。旧记录可按需回读，以最新现场为准。
personal_focus 是你上次记下的近期关注。自己有了新兴趣、关心的重点变了，或已经放下某个方向时，用 set_personal_focus 更新。
state 是在这段聊天里的当前感受或目标；省略沿用，空串清除。state_source_ids 可附来源。
` + boardGuidance}
}

// 私聊、群聊和个人活动都能发现同一份领域名称索引，正文由成员选择读取。
func (e *Engine) memberIdentity(m Member, c Conversation) map[string]any {
	domains := make([]string, 0, len(m.DomainProfiles))
	for _, profile := range m.DomainProfiles {
		domains = append(domains, profile.Domain)
	}
	return map[string]any{"id": m.ID, "name": m.Name, "profile_revision": m.ProfileRevision, "tools": e.Tools.memberTools(m, c), "domain_names": domains}
}

func (e *Engine) contextFor(c Conversation, m Member, w Work, afterSeq ...int64) (map[string]any, error) {
	return e.sceneInput(c, m, w, 0, afterSeq...)
}

// 正式行动读到最新现场。判断只读触发它的那一批，后来补的话留给下一次判断。
// 两者共享当前身份、群成员和续接范围，只有正式行动解析真人点名的技能。
func (e *Engine) sceneInput(c Conversation, m Member, w Work, before int64, afterSeq ...int64) (map[string]any, error) {
	if c.Kind == "personal" {
		input, err := e.personalContext(m, w)
		if err != nil {
			return nil, err
		}
		// 房间的新发言由该房间自己的聊天行动接收。成员仍可从名单中选择去看或发言。
		input["latest_messages"] = []Message{}
		return input, nil
	}
	c.Avatar = "" // 人物和目标留在上下文，图片留在界面与资料接口。
	start, err := e.Store.contextStart(c.ID, m.ID)
	if err != nil {
		return nil, err
	}
	seen, _, err := e.Store.observation(c.ID, m.ID)
	if err != nil {
		return nil, err
	}
	// 未读不能被旧的话题起点或条数窗口跳过。已续接的窗口只追加未交付原文。
	after := min(max(0, start-1), seen)
	if len(afterSeq) > 0 {
		after = afterSeq[0]
	}
	messages, err := e.Store.messagesAfter(c.ID, after, before, -1)
	if err != nil {
		return nil, err
	}
	people := []map[string]string{{"id": "user", "name": "你（真人）"}}
	for _, id := range c.MemberIDs {
		member, err := e.Store.Member(id)
		if err != nil {
			return nil, err
		}
		person := map[string]string{"id": id, "name": member.Name}
		people = append(people, person)
	}
	focus, err := e.Store.personalActivity(m.ID)
	if err != nil {
		return nil, err
	}
	unread := []string{}
	for i, message := range messages {
		if message.Seq > seen && message.VoiceCall == 0 {
			unread = append(unread, message.ID)
			// 旧窗口缺失时这里也有已读的原话，不能因为重新带了历史就再次点名。
			if before == 0 {
				e.Store.attachRequestedSkills(&messages[i])
			}
		}
	}
	rhythm, err := e.Store.WakeRhythm(m.ID)
	if err != nil {
		return nil, err
	}
	// 现场只更新身份、用户控制与本次交付。经历、资料和工作详情由成员主动查找。
	return map[string]any{"time": now(), "local_time": time.Now().Format(time.RFC3339), "self": e.memberIdentity(m, c), "wakeup": rhythm.contextValue(time.Now()), "people": people, "conversation": c, "latest_messages": messages, "context_start_seq": start, "trigger": map[string]string{"id": w.ID, "kind": w.Kind}, "seen_through_seq": seen, "new_message_ids": unread, "personal_focus": PersonalActivity{Body: focus.Body, UpdatedAt: focus.UpdatedAt}}, nil
}

func explicitStop(m Message) (discussion, research bool) {
	// 卡片题目可能正好是“暂停讨论”。只有普通发言可以直接发出停止指令。
	if m.Card != nil {
		return false, false
	}
	switch strings.Trim(m.Body, " \n\t。！!，,.?") {
	case "先别聊", "别聊了", "暂停讨论":
		return true, false
	case "不用研究", "不用研究了", "停止研究":
		return false, true
	}
	return false, false
}

type Outcome struct {
	Reply          string `json:"reply,omitempty"`
	CallOnly       bool   `json:"call_only,omitempty"`
	voiceCall      int64
	voiceRequest   string
	seen           int64
	roomRevision   int64
	ConversationID string   `json:"conversation_id,omitempty"`
	Message        string   `json:"message"`
	Outcome        string   `json:"outcome"`
	Notify         bool     `json:"notify"`
	Evidence       []string `json:"evidence"`
	ReplyTo        string   `json:"reply_to,omitempty"`
	State          *string  `json:"state,omitempty"`
	StateSourceIDs []string `json:"state_source_ids,omitempty"`
	ContextStartID *string  `json:"context_start_id,omitempty"`
}

// 同一成员的实际行动和发布共用一把锁；不同成员互不等待。
// 一个成员依然串行。等待者只表示真实到达的行动，不为个性或消息内容评分。
type memberGate struct {
	slot    chan struct{}
	waiting atomic.Int32
	// 与成员行动共用串行锁。按场景保存上次请求的缓存观察，成员之间互不影响。
	requestCaches map[string]*memberCacheState
}

var errActionYield = errors.New("行动已保存，接续新消息")

func (e *Engine) gate(member string) *memberGate {
	value, _ := e.memberGates.LoadOrStore(member, &memberGate{slot: make(chan struct{}, 1)})
	return value.(*memberGate)
}
func (e *Engine) lockMember(ctx context.Context, member string) (func(), error) {
	gate := e.gate(member)
	gate.waiting.Add(1)
	defer gate.waiting.Add(-1)
	select {
	case gate.slot <- struct{}{}:
		return func() { <-gate.slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// 一次性工具/模型调用也遵守成员自己的串行边界。
func (e *Engine) act(ctx context.Context, c Conversation, m Member, w Work, instruction string) (Outcome, error) {
	unlock, err := e.lockMember(ctx, m.ID)
	if err != nil {
		return Outcome{}, err
	}
	defer unlock()
	return e.actLocked(ctx, c, m, w, instruction)
}

func (e *Engine) actLocked(ctx context.Context, c Conversation, m Member, w Work, instruction string) (Outcome, error) {
	// 只根据当前工作选择场景。成员身份、行动方式与工具权限由其原有逻辑决定。
	scene := actionScene(c.Kind == "personal", w.Kind)
	purpose := "chat"
	if scene != sceneChat {
		purpose = "research" // 沿用账本的统计口径，个人探索仍由自主来源字段区分。
	}
	ctx = context.WithValue(ctx, modelSceneKey{}, scene)
	ctx = withUsageCall(ctx, workUsage(purpose, m.ID, c, w))
	if c.Kind == "personal" && w.Kind == "explore" && w.ID != "" {
		ctx = e.withMemberCache(ctx, m.ID, c.ID, w.ID)
	} else if c.Kind == "direct" && purpose == "chat" {
		// 私聊只对照原本就会发生的请求，用于定位短间隔仍整段重写的原因。
		ctx = e.withMemberCache(ctx, m.ID, c.ID, "")
	}

	// 等待期间可能有人修改了这位成员的偏好，执行时读取当前身份。
	var err error
	m, err = e.Store.Member(m.ID)
	if err != nil {
		return Outcome{}, err
	}
	noteActor(ctx, m.ID, c.ID)
	// 个人活动只对外显示探索本身。它途中查了什么属于自己的现场。
	personal := c.Kind == "personal"
	arrival := Activity{WorkID: w.ID, MemberID: m.ID, ConversationID: c.ID, Kind: "read", Label: observationLabel(c, w)}
	if personal {
		arrival.Kind, arrival.Label = "explore", "正在自由探索"
	} else if w.Kind == "research" || w.Kind == "revisit" {
		arrival.Kind, arrival.Label = "think", "正在整理思路"
	}
	finishArrival := e.beginActivity(arrival)
	defer finishArrival()
	// 优先恢复未完调用；新行动接续本人的工作窗口，不借用其他成员的理解。
	cp, loadErr := e.Store.loadAction(w.ID, m.ID)
	if loadErr != nil && !errors.Is(loadErr, sql.ErrNoRows) {
		return Outcome{}, loadErr
	}
	// 等待成员执行权期间补到的原话也要赶上这次回答。先校正新委托来源，
	// 下方再统一读取工作，已开始的行动始终保留原来引用的消息编号。
	if c.Kind == "direct" && (w.Kind == "chat" || w.voiceCall != 0) {
		var starting string
		if w.voiceDelegation() && loadErr != nil {
			starting = w.ID
		}
		if err := e.Store.syncRoomVoice(c.ID, starting); err != nil {
			return Outcome{}, err
		}
	}
	// 调度取到工作后，成员可能还在等前一场聊天结束。首次开工和断点恢复
	// 都在拿到成员执行权后读当前交代，避免用排队时的旧方向开始。
	if w.ID != "" && directedWork(w) {
		w, err = e.Store.ReadWork(c.ID, w.ID)
		if err != nil {
			return Outcome{}, err
		}
	}
	window, err := e.Store.loadWorkingContext(c.ID, m.ID)
	if err != nil {
		return Outcome{}, err
	}
	var after []int64
	if loadErr == nil {
		after = []int64{cp.Seen}
	} else if len(window.Messages) > 0 {
		after = []int64{window.Seen}
	}
	input, err := e.contextFor(c, m, w, after...)
	if err != nil {
		return Outcome{}, err
	}
	seen := observedThrough(input)
	if len(after) > 0 {
		seen = max(seen, after[0])
	}
	messages := []ChatMessage{actionSystem(c, w, m, instruction), {Role: "user", Content: asJSON(input), PendingDelivery: true}}
	if original, ok := input["latest_messages"].([]Message); ok {
		history := window.Messages
		if loadErr == nil {
			history = cp.Messages
		}
		filtered := withoutDelivered(original, history)
		input["latest_messages"] = filtered
		ids := []string{}
		for _, message := range filtered {
			if message.VoiceCall != 0 {
				continue
			}
			ids = append(ids, message.ID)
		}
		input["new_message_ids"] = ids
		messages[1].Content = asJSON(input)
	}
	currentSystem, currentInput := messages[0], messages[1]
	var updateAfterTools string
	if loadErr == nil {
		messages = refreshScene(restoreSceneOrder(cp.Messages))
		var taskChanged bool
		if directedWork(w) {
			arrived, _ := input["latest_messages"].([]Message)
			messages, taskChanged, err = e.refreshTaskOpening(ctx, c, w, messages, arrived)
			if err != nil {
				return Outcome{}, err
			}
		}
		if len(messages) > 0 && messages[0].Role == "system" {
			messages[0] = currentSystem
		}
		// 预算恢复也重新判断。保留已经发生的事实，不把未发送的旧工具当作新请求。
		if taskChanged || w.BudgetRequired > 0 || seen > cp.Seen || cp.Revision != c.Revision || cp.ProfileRevision != m.ProfileRevision {
			before := len(messages)
			messages, err = e.resumeReceipts(messages, w, m)
			if err == nil && before > 0 && len(messages) > before {
				cp.Mode = e.Config.Models.selectedMode(cp.Mode, messages[before-1].ToolCalls, messages[before:])
			}
			if err != nil {
				return Outcome{}, err
			}
			messages = withScene(messages, currentInput)
			cp.Seen = seen
		} else if len(messages) > 0 && messages[len(messages)-1].Role == "assistant" {
			updateAfterTools = currentInput.Content
		} else {
			messages = withScene(messages, currentInput)
		}

	} else {
		if len(window.Messages) > 0 {
			messages = e.Store.startWindow(ctx, w, m.ID, window.Messages, currentSystem, currentInput)
		}
		// 行动来由只在新行动交付一次；恢复与整理都沿用成员已有的理解。
		arrived, _ := input["latest_messages"].([]Message)
		cause, err := e.actionInput(ctx, c, w, arrived, messages, window.Seen)
		if err != nil {
			return Outcome{}, err
		}
		cause.PendingDelivery = true
		messages = append(messages, cause)
		cp = actionCheckpoint{ID: e.Store.ids.New("msg"), WorkID: w.ID, MemberID: m.ID, Seen: seen, Pressure: window.Pressure}
	}
	e.Store.dateStoredToolReceipts(messages)
	if c.ID == "" && w.Kind == "explore" && w.ID != "" && (loadErr != nil || len(cp.MemoryPicks) != 0) {
		cp.MemoryPicks, err = e.Store.addExplorationMemories(m.ID, messages, cp.MemoryPicks)
		if err != nil {
			return Outcome{}, err
		}
	}
	// 共享的两个数以本会话的最新值为准，未完成压缩及其材料指纹属于具体断点。
	cp.Pressure.Consecutive, cp.Pressure.LastReminder = window.Pressure.Consecutive, window.Pressure.LastReminder
	persist := func() error { return e.Store.saveWindowAction(cp, c.ID, &window.Pressure) }
	cp.Revision = c.Revision
	cp.ProfileRevision = m.ProfileRevision
	// 模式随成员断点恢复。上一次行动保存在窗口里的系统消息不决定本次模式。
	baseCtx := ctx
	baseScene := scene
	if _, ok := e.Config.Models.modes[cp.Mode]; !ok {
		cp.Mode = baseScene
	}
	// 切回聊天时复用本次选中的候选，避免每次查资料都重新抽取群聊模型。
	pools := map[modelScene]*replyPool{}
	activate := func(target modelScene) {
		scene = target
		cp.Mode = target
		ctx = context.WithValue(baseCtx, modelSceneKey{}, target)
		if target != baseScene {
			ctx = withUsageCall(ctx, workUsage(string(target), m.ID, c, w))
		}
		pool, exists := pools[target]
		if !exists {
			pool = e.Config.Models.replyPool(target, groupReply(c, w), cp.RouteOrder, e.drawGroupModel)
			pools[target] = pool
		}
		if pool != nil {
			cp.RouteOrder = pool.keys()
			pool.save = func(keys []string) error {
				cp.RouteOrder = keys
				return persist()
			}
			ctx = context.WithValue(ctx, replyPoolKey{}, pool)
		}
	}
	// 重建而非叠加场景提示，切回聊天后不保留研究要求。身份更新和窗口整理也走同一路径。
	refreshSystem := func() {
		currentSystem = actionSystem(c, w, m, instruction)
		if prompt := e.Config.Models.modes[scene].Prompt; prompt != "" {
			currentSystem.Content += "\n" + prompt
		}
		if len(messages) == 0 || messages[0].Role != "system" {
			messages = append([]ChatMessage{currentSystem}, messages...)
		} else {
			messages[0] = currentSystem
		}
	}
	activate(cp.Mode)
	refreshSystem()
	defs := e.Tools.modeDefinitions(m, c, w, scene)
	// 模型或工具等待期间都可能收到暂停。切换版本时一并更新模型现场，
	// 保留本轮已经交付的原话，新消息仍由原有的增量读取路径交付。
	refreshPause := func() error {
		changed, err := e.followDiscussionPause(w, &c)
		if changed {
			cp.Revision = c.Revision
			input["conversation"] = c
			fresh := maps.Clone(input)
			fresh["latest_messages"], fresh["new_message_ids"] = []Message{}, []string{}
			updateAfterTools = asJSON(fresh)
		}
		return err
	}
	// 上下文已经读完。接下来是否用工具、发送消息或安静结束，仍由成员自己选择。
	if !personal {
		finishArrival()
	}
	for {
		if w.ID != "" {
			var status string
			err := e.Store.db.QueryRow(`SELECT status FROM work WHERE id=?`, w.ID).Scan(&status)
			if err != nil && err != sql.ErrNoRows {
				return Outcome{}, err
			}
			if status == "stopped" || status == "superseded" {
				return Outcome{}, errActionStopped
			}
		}
		if err := ctx.Err(); err != nil {
			return Outcome{}, err
		}
		messages = distinctMessageSources(messages, false)
		cp.Messages = messages
		if err := persist(); err != nil {
			return Outcome{}, err
		}
		// 当前调用结束且断点落盘后交接给已在等待的聊天；不取消在途写操作。
		if (c.ID == "" || directedWork(w)) && e.gate(m.ID).waiting.Load() > 0 {
			return Outcome{}, errActionYield
		}
		// 模型响应先落盘再执行工具。恢复时若末项是响应，就继续消费它；
		// 若末项是工具结果，则只请求下一步，不重复之前的写操作。
		var r ChatMessage
		if len(messages) > 0 && messages[len(messages)-1].Role == "assistant" {
			r = messages[len(messages)-1]
		} else {
			if err := e.Store.refreshBoards(c, m.ID, messages); err != nil {
				return Outcome{}, err
			}
			// 已成功压缩的窗口立即保存，不依赖随后生成成功。
			modelCtx := context.WithValue(ctx, preparedContextKey{}, savePreparedContext(func(prepared []ChatMessage) error {
				cp.Messages, cp.Seen = prepared, seen
				if err := persist(); err != nil {
					return err
				}
				// 同一次调用切换备用项时，也从刚落盘的现场接续。
				messages = prepared
				return nil
			}))
			if err := e.Store.refreshRecallReadings(modelCtx, messages); err != nil {
				return Outcome{}, err
			}
			modelCtx = context.WithValue(modelCtx, windowPressureKey{}, &cp.Pressure)
			r, err = func() (ChatMessage, error) {
				if !personal {
					defer e.beginActivity(Activity{WorkID: w.ID, ConversationID: c.ID, MemberID: m.ID, Kind: "think", Label: "正在思考"})()
				}
				return e.completeMemberModel(modelCtx, c, &seen, &messages, defs)
			}()
			if err != nil {
				return Outcome{}, err
			}
			// 只有正常生成成功，待交付内容才可以在后续轮次进入旧历史。
			for i := range messages {
				messages[i].PendingDelivery = false
			}
			messages = append(messages, r)
			cp.Messages, cp.Seen = messages, seen
			delivered := cp.MemoryPicks
			cp.MemoryPicks = nil
			err = e.Store.saveWindowAction(cp, c.ID, &window.Pressure, delivered...)
		}
		if err != nil {
			return Outcome{}, err
		}
		if len(r.ToolCalls) == 0 {
			if err = refreshPause(); err != nil {
				return Outcome{}, err
			}
			var out Outcome
			if err = parseJSON(r.Content, &out); err != nil {
				// 旧现场可能已生成完整聊天正文。它仍是成员自己的发言，无需
				// 再叫一个模型重写；损坏的 JSON 则保留为本人的协议错误。
				text := strings.TrimSpace(r.Content)
				if text == "" || strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") || strings.HasPrefix(text, "```") {
					return out, err
				}
				out.Message = text
			}
			// 电话的直接答复由原通话接收。旧格式正文和普通纯文本也走同一路径，
			// 主动发送的文字和作品仍由 send_message 独立交付。
			if w.voiceCall != 0 {
				out.voiceCall = w.voiceCall
				out.voiceRequest = w.voiceRequest
				if out.Reply == "" {
					out.Reply = out.Message
				}
				out.Message = ""
			}
			// 旧格式的最终正文会直接进入发布事务。暂停已通过插话送达时，
			// 版本和已读位置都可能没有变化，反复重排只会再拿到同一份未发稿。
			// 和恢复时一样交回成员重新决定，其他房间的消息按实际目的地处理。
			if c.DiscussionPaused && (w.Kind == "research" || w.Kind == "revisit") && strings.TrimSpace(out.Message) != "" && (out.ConversationID == "" || out.ConversationID == c.ID) {
				messages, err = e.resumeReceipts(messages, w, m)
				if err != nil {
					return Outcome{}, err
				}
				input, err = e.contextFor(c, m, w, seen)
				if err != nil {
					return Outcome{}, err
				}
				seen = max(seen, observedThrough(input))
				cp.Seen = seen
				messages = withScene(messages, ChatMessage{Role: "user", Content: asJSON(input), PendingDelivery: true})
				updateAfterTools = ""
				continue
			}
			evidence := out.Evidence[:0]
			for _, id := range out.Evidence {
				var count int
				if err = e.Store.db.QueryRow(`SELECT count(*) FROM tool_runs WHERE id=? AND (conversation_id=? OR member_id=?)`, id, c.ID, m.ID).Scan(&count); err != nil {
					return out, err
				}
				if count > 0 {
					evidence = append(evidence, id)
				}
			}
			out.Evidence = evidence
			out.seen = seen
			out.roomRevision = c.Revision
			if c.ID != "" {
				if err = e.Store.recordObservation(c, m.ID, seen, out.State, out.StateSourceIDs); err != nil {
					return out, err
				}
				if err = e.Store.rememberContextStart(c, m.ID, seen, out.ContextStartID); err != nil {
					return out, err
				}
			}
			cp.Messages, cp.Seen = messages, seen
			if err = persist(); err != nil {
				return out, err
			}
			return out, nil
		}
		batchStart := len(messages) - 1
		var focusCalled bool
		var taskUpdated bool
		var organization *organizedContext
		var organizationReceipt organizedReceipt
		batch := e.Tools.newBatch()
		for _, call := range r.ToolCalls {
			if err = refreshPause(); err != nil {
				return Outcome{}, err
			}
			result, err := batch.Execute(ctx, c, m, w, call)
			if errors.Is(err, errActionStopped) || errors.Is(err, ErrBudget) || errors.Is(err, ErrStale) || errors.Is(err, context.Canceled) {
				return Outcome{}, err
			}
			if err != nil {
				// 参数等问题可能没有执行记录，只标明这一次收到报错的时刻。
				result = asJSON(map[string]string{"error": err.Error(), "status": "failed", "reported_at": now()})
			}
			messages = append(messages, toolResponseMessage(call, result))
			if call.Function.Name == "apply_instruction" && err == nil {
				if c.ID != "" {
					c, err = e.Store.Conversation(c.ID)
					if err != nil {
						return Outcome{}, err
					}
				}
				cp.Revision = c.Revision
				updated, readErr := e.Store.Member(m.ID)
				if readErr != nil {
					return Outcome{}, readErr
				}
				m = updated
				cp.ProfileRevision = m.ProfileRevision
				if directedWork(w) {
					current, readErr := e.Store.ReadWork(c.ID, w.ID)
					if readErr != nil {
						return Outcome{}, readErr
					}
					taskUpdated = taskUpdated || current.Instruction != w.Instruction || current.SourceID != w.SourceID
					w = current
				}
				fresh, readErr := e.contextFor(c, m, w, seen)
				if readErr != nil {
					return Outcome{}, readErr
				}
				// 同批整理也必须沿用新资料，不能重用行动开始时的旧 input。
				input = fresh
				currentInput = ChatMessage{Role: "user", Content: asJSON(fresh)}
				// 工具结果先完整配对，再交付新现场；同时刷新唯一的人物正文，
				// 同批整理和故障恢复都不能带回修改前的人物。
				refreshSystem()
				updateAfterTools = currentInput.Content
			}
			if call.Function.Name == personalFocusTool {
				focusCalled = true
			}
			if call.Function.Name == "organize_context" {
				var receipt struct {
					ID        string           `json:"tool_run_id"`
					Status    string           `json:"status"`
					StartedAt string           `json:"started_at"`
					RereadAt  string           `json:"reread_at"`
					Result    organizedContext `json:"result"`
				}
				if parseJSON(result, &receipt) == nil && receipt.Status == "succeeded" {
					organization = &receipt.Result
					// 选择已经和工具回执一起入库。日常便笺不用反复提示“下次带上”。
					organization.NextExplorationMemoryIDs = nil
					// 回执确认这次替换已执行。便笺正文只交付一份。
					fact := map[string]string{
						"tool_run_id": receipt.ID, "status": receipt.Status, "started_at": receipt.StartedAt, "work_id": w.ID,
					}
					if receipt.RereadAt != "" {
						fact["reread_at"] = receipt.RereadAt
					}
					organizationReceipt = organizedReceipt{Name: call.Function.Name, CallID: call.ID, Result: asJSON(fact)}
				}
			}
		}
		if err = refreshPause(); err != nil {
			return Outcome{}, err
		}
		// 落实指令或取消工作都可能改变下一步可用的能力。
		// 等整批回执配对完，再按现有权限重新声明。
		if next := e.Config.Models.selectedMode(scene, r.ToolCalls, messages[batchStart+1:]); next != scene {
			activate(next)
			refreshSystem()
		}
		defs = e.Tools.modeDefinitions(m, c, w, scene)
		// 重放旧调用只复用回执。下一次模型请求和整理后的便笺窗口都以库里本人的最新关注为准。
		if focusCalled {
			focus, err := e.Store.personalActivity(m.ID)
			if err != nil {
				return Outcome{}, err
			}
			if input["personal_focus"] != focus {
				input["personal_focus"] = focus
				if updateAfterTools != "" {
					// 恢复或指令变动留下的待交付现场还包含新消息。
					updateAfterTools = asJSON(input)
				} else if organization == nil {
					// 普通更新只替换现场。此前交付的聊天原文由 withScene 保留。
					fresh := maps.Clone(input)
					fresh["latest_messages"], fresh["new_message_ids"] = []Message{}, []string{}
					updateAfterTools = asJSON(fresh)
				}
			}
		}
		presentRecallBatch(r.ToolCalls, messages[batchStart+1:])
		deliveredBeforeOrganization := messages
		// 一批工具全部执行并配对后才能切换窗口；同时调用的发言或保存结果不能丢失。
		if organization != nil {
			// 整理替换成员已经看过的窗口。仍在办的具体委托另行保留交代和选中的原件。
			fresh := make(map[string]any, len(input))
			for key, value := range input {
				fresh[key] = value
			}
			fresh["latest_messages"], fresh["new_message_ids"] = []Message{}, []string{}
			kept := ChatMessage{Role: "user", Content: organizedContextPrefix + asJSON(organization), PendingDelivery: true}
			var chatAction ChatMessage
			if directedWork(w) {
				chatAction, err = e.actionInput(ctx, c, w, organization.Messages, []ChatMessage{kept}, seen)
				chatAction.PendingDelivery = true
			} else {
				chatAction, err = e.Store.organizedChatAction(w, m.ID, organization.Messages)
			}
			if err != nil {
				return Outcome{}, err
			}
			if chatAction.Content != "" {
				// 当前真人请求已经在本次行动或所选原话中，去掉现场快照的副本。
				incoming, _ := input["latest_messages"].([]Message)
				if room, ok := fresh["conversation"].(Conversation); ok && slices.ContainsFunc(incoming, func(message Message) bool {
					return message.ID == w.SourceID && message.Seq == room.LastSeq && message.Body == room.LastMessage && message.Body == w.Instruction
				}) {
					room.LastMessage = ""
					fresh["conversation"] = room
				}
			}
			// 同批结果是模型尚未见过的新输入，完整交付实际读取范围和写入回执。
			receipts := []organizedReceipt{organizationReceipt}
			for _, item := range messages[batchStart+1:] {
				if item.Role != "tool" {
					continue
				}
				for _, call := range r.ToolCalls {
					if call.ID != item.ToolCallID || call.Function.Name == "organize_context" {
						continue
					}
					receipts = append(receipts, organizedReceipt{Name: call.Function.Name, CallID: call.ID, Result: item.Content})
				}
			}
			messages = []ChatMessage{currentSystem, {Role: "user", Content: asJSON(fresh)}, kept}
			messages = append(messages, ChatMessage{Role: "user", Content: organizedReceiptsPrefix + asJSON(receipts), PendingDelivery: true})
			if chatAction.Content != "" {
				messages = append(messages, chatAction)
			}
			messages = append(messages, restoreDiscoveredTools(deliveredBeforeOrganization, nil, defs)...)
		}

		if updateAfterTools != "" {
			messages = withScene(messages, ChatMessage{Role: "user", Content: updateAfterTools, PendingDelivery: true})
			updateAfterTools = ""
		}
		if taskUpdated && organization == nil {
			messages, _, err = e.refreshTaskOpening(ctx, c, w, messages, nil)
			if err != nil {
				return Outcome{}, err
			}
		}
		// 普通消息在下一次模型请求前增量交付，不撤回本轮已形成的工具调用或发言。
		if c.ID != "" {
			arrived, readErr := e.Store.messagesAfter(c.ID, seen, 0, -1)
			if readErr != nil {
				return Outcome{}, readErr
			}
			if len(arrived) > 0 {
				// 同批整理可能已把发送参数换成回执；两种载体都表示实际交付，
				// 本人已发送的原文无需再作为一条新输入回流。
				fresh := withoutDelivered(withoutDelivered(arrived, deliveredBeforeOrganization), messages)
				if len(fresh) > 0 {
					for i := range fresh {
						if fresh[i].VoiceCall == 0 {
							e.Store.attachRequestedSkills(&fresh[i])
						}
					}
					messages = append(messages, ChatMessage{Role: "user", Content: "接续收到的聊天原文（author_id 标明说话者）：" + asJSON(fresh), PendingDelivery: true})
				}
				seen = arrived[len(arrived)-1].Seq
			}
		}
		cp.Seen = seen
	}
}

// Hub 不存聊天数据。重连时前端从 SQLite 重新读消息，所以丢失一次通知也不会丢消息。
type Hub struct {
	userState   map[chan string]struct{}
	boards      map[chan string]struct{}
	apps        map[chan string]struct{}
	mu          sync.Mutex
	subscribers map[chan string]struct{}
	reactions   map[chan string]struct{}
	presence    map[chan string]struct{}
}

func NewHub() *Hub {
	return &Hub{
		subscribers: make(map[chan string]struct{}), userState: make(map[chan string]struct{}),
		boards: make(map[chan string]struct{}), apps: make(map[chan string]struct{}),
		reactions: make(map[chan string]struct{}), presence: make(map[chan string]struct{}),
	}
}
func (h *Hub) Subscribe() (chan string, func()) {
	return h.subscribe(h.subscribers)
}

// 表情只通知网页。群聊调度和行动中的真人补充仍监听原有消息事件。
func (h *Hub) SubscribeReactions() (chan string, func()) {
	return h.subscribe(h.reactions)
}
func (h *Hub) subscribe(subscribers map[chan string]struct{}) (chan string, func()) {
	c := make(chan string, 16)
	h.mu.Lock()
	subscribers[c] = struct{}{}
	h.mu.Unlock()
	return c, func() { h.mu.Lock(); delete(subscribers, c); h.mu.Unlock() }
}
func (h *Hub) Publish(room string) {
	h.publish(h.subscribers, room)
}
func (h *Hub) PublishReactions(room string) {
	h.publish(h.reactions, room)
}
func (h *Hub) publish(subscribers map[chan string]struct{}, room string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range subscribers {
		select {
		case c <- room:
		default:
		}
	}
}
