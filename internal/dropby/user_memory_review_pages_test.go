package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/model/openai"
)

func TestUserMemoryLongMessageReadsTailBeforeCommitAndCanRetry(t *testing.T) {
	s, room, actor := fixture(t)
	ctx := t.Context()
	const tail = "🚲前面说的是我同事，我本人一直住在苏州。"
	long := memoryStoreMessage(t, s, room, "我搬到了上海。"+strings.Repeat("通勤日记🚃，记录经过的路口。", 360)+tail, now())

	chars := []rune(long.Body)
	cfg := testConfig()
	failure := errors.New("阅读中途服务中断")
	interrupt := true
	readThrough, reads, finalReads := 0, 0, 0
	checkpoint := func() UserMemorySnapshot {
		t.Helper()
		state, err := s.UserMemorySnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	reader := finishAfterRemember(func(_ context.Context, messages []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		// 只按请求实际长度模拟容量，阅读笔记和最终整理共享同一限制。
		payload := messages[1].Content
		if utf8.RuneCountInString(payload) > 1200 {
			return ChatMessage{}, model.ErrInputTooLarge
		}
		if messages[0].Content == memoryReadingPrompt {
			var page struct {
				Note  string              `json:"previous_note"`
				Parts []memoryReadingPart `json:"parts"`
			}
			if err := json.Unmarshal([]byte(payload), &page); err != nil {
				t.Fatal(err)
			}
			for _, p := range page.Parts {
				if p.Kind != "new_message" {
					continue
				}
				if p.ID != long.ID || p.Author != "user" || p.Total != len(chars) || p.Offset != readThrough {
					t.Fatal("分段的消息或字符位置有误", p.ID, p.Offset, readThrough)
				}
				if interrupt && readThrough > 0 {
					return ChatMessage{}, failure
				}
				n := utf8.RuneCountInString(p.Text)
				if string(chars[p.Offset:p.Offset+n]) != p.Text {
					t.Fatal("多字节原话未完整交付")
				}
				readThrough += n
				reads++
				page.Note = "开头提到了搬往上海，归属待核。"
				if readThrough == len(chars) {
					page.Note = "结尾澄清上海是同事的经历，本人仍在苏州。"
				}
			}
			if state := checkpoint(); state.Cursors[room.ID] != 0 || len(state.Entries) != 0 {
				t.Fatal("分段笔记提前进入档案", state)
			}
			return jsonReply(map[string]any{"note": page.Note}), nil
		}
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(payload), &in); err != nil {
			t.Fatal(err)
		}

		if readThrough != len(chars) || !strings.Contains(in.SourceNote, "同事") || !strings.Contains(in.SourceNote, "苏州") {
			t.Fatal("未读完结尾就开始最终判断", readThrough, in)
		}
		finalReads++
		if finalReads == 1 {
			return dreamLookup(map[string]any{"id": long.ID, "offset": 0, "length": 100}), nil
		}
		part := dreamResult(t, messages)
		if finalReads == 2 {
			if part.Next != 100 || part.Message.Body != string(chars[:100]) {
				t.Fatal(part)
			}
			return dreamLookup(map[string]any{"id": long.ID, "offset": len(chars) - len([]rune(tail)), "length": -1}), nil
		}
		if part.Message.ID != long.ID || part.Message.Body != tail {
			t.Fatal(part)
		}
		return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Body: "本人仍在苏州", Kind: "stated", SourceIDs: []string{long.ID}}}}), nil
	})
	e := NewEngine(s, reader, cfg)
	if ok, err := e.reviewUserMemory(ctx); ok || !errors.Is(err, failure) || readThrough == 0 {
		t.Fatal(ok, err, readThrough)
	}
	if state := checkpoint(); state.Cursors[room.ID] != 0 || len(state.Entries) != 0 {
		t.Fatal(state)
	}

	// 上次只读了一部分。重建引擎从原消息再读，成功时一次性提交。
	interrupt, readThrough = false, 0
	e = NewEngine(s, reader, cfg)
	if ok, err := e.reviewUserMemory(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	items := memoryStoreRead(t, s, actor.ID, now())
	if state := checkpoint(); state.Cursors[room.ID] != long.Seq || reads < 3 || finalReads != 3 || len(items) != 1 || !slices.Equal(items["本人仍在苏州"].SourceIDs, []string{long.ID}) {
		t.Fatal(state, items, reads, finalReads)
	}
}

func TestUserMemoryOversizeIndexReadsLaterPageAndSelectedSource(t *testing.T) {
	s, room, _ := fixture(t)
	var changes []UserMemoryChange
	var target Message
	for i := 0; i < 9; i++ {
		target = memoryStoreMessage(t, s, room, fmt.Sprintf("第 %d 种录音材料", i+1), now())
		changes = append(changes, UserMemoryChange{Action: "upsert", Body: target.Body, Kind: "stated", SourceIDs: []string{target.ID}, Reason: "记下材料的来历"})
	}
	memoryStoreApply(t, s, target, changes...)
	old := memoryStoreRead(t, s, "", now())[target.Body]
	fresh := memoryStoreMessage(t, s, room, "最后那种材料就是磁带。", now())
	var offsets []int
	gotDetails, gotSource := false, false
	e := NewEngine(s, finishAfterRemember(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if in.IndexPage == nil || len(in.Index) > 2 {
			return ChatMessage{}, ErrContextCapacity
		}
		page := in.IndexPage
		if page.Total != len(changes) || in.Chats[0].New[0].Text != fresh.Body || len(in.Index) != page.Next-page.Offset {
			t.Fatal(in)
		}
		if page.Offset > 0 && in.PageNote != "查找最后一种材料" {
			t.Fatal("翻页丢了正在查证的问题")
		}
		offsets = append(offsets, page.Offset)
		if !slices.ContainsFunc(in.Index, func(row userMemoryEntryIndex) bool { return row.ID == old.ID }) {
			return jsonReply(map[string]any{"read_index_offset": page.Next, "page_note": "查找最后一种材料"}), nil
		}
		if len(msgs) == 2 {
			return dreamLookup(map[string]any{"id": old.ID, "include_source_bodies": true}), nil
		}
		result := dreamResult(t, msgs)
		gotDetails = result.Entry.ID == old.ID && result.Entry.Reason == "记下材料的来历"
		gotSource = len(result.Messages) == 1 && result.Messages[0].ID == target.ID && result.Messages[0].Body == target.Body
		return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", ID: old.ID, Body: "最后那种材料是磁带", SourceIDs: []string{fresh.ID}}}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	rows := memoryStoreRead(t, s, "", now())
	if !gotDetails || !gotSource || !slices.Equal(slices.Compact(offsets), []int{0, 2, 4, 6, 8}) || len(rows) != len(changes) || rows["最后那种材料是磁带"].ID != old.ID {
		t.Fatal(offsets, gotDetails, gotSource, rows)
	}
}

func TestUserMemoryCapacityRecognizesResponsesRejection(t *testing.T) {
	for _, code := range []string{"context_length_exceeded", "invalid_request_error"} {
		t.Run(code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": "request rejected"}})
			}))
			defer server.Close()
			client := openai.Client{HTTP: server.Client(), BaseURL: server.URL}
			_, err := client.Generate(t.Context(), []byte("{}"))
			if err == nil || memoryCapacity(err) != (code == "context_length_exceeded") {
				t.Fatal(err)
			}
		})
	}
}

func TestUserMemoryLongQuotedSourceAndSingleIndexEntry(t *testing.T) {
	s, room, actor := fixture(t)
	story := strings.Repeat("录音带侧标🎵，", 350) + "最末是甲面现场录音。"
	seed := memoryStoreMessage(t, s, room, story, now())
	memoryStoreApply(t, s, seed, UserMemoryChange{Action: "upsert", Body: story, Kind: "stated", SourceIDs: []string{seed.ID}, Reason: "第一盒录音的记录"})
	old := memoryStoreRead(t, s, "", now())[story]
	memoryStoreApply(t, s, memoryStoreMessage(t, s, room, "先聊别的。", now()))
	next := userMessage(room, "刚找到了另外一卷。")
	next.ReplyTo = seed.ID
	if err := s.AddUserMessage(next, 0); err != nil {
		t.Fatal(err)
	}

	// 单条目录和它引用的原话都放不进窗口。先看到同一来源的结尾，
	// 再按目录编号取完整条目。后一次读取应复用已读原话，不重复扫目录正文。
	finished := map[string]int{}
	e := NewEngine(s, finishAfterRemember(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		if len(msgs) > 2 || utf8.RuneCountInString(msgs[1].Content) > 1050 {
			return ChatMessage{}, model.ErrInputTooLarge
		}
		if msgs[0].Content == memoryReadingPrompt {
			var in struct {
				Parts []memoryReadingPart `json:"parts"`
				Prior string              `json:"previous_note"`
			}
			if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
				t.Fatal(err)
			}
			for _, p := range in.Parts {
				if p.Offset+utf8.RuneCountInString(p.Text) != p.Total {
					continue
				}
				switch p.Kind {
				case "source_message":
					if p.ID != seed.ID || !strings.HasSuffix(p.Text, "最末是甲面现场录音。") {
						t.Fatal(p)
					}
				case "recall_result":
				case "entry_index":
					if p.ID != old.ID {
						t.Fatal(p)
					}
				default:
					continue
				}
				finished[p.Kind]++
				in.Prior += " " + p.Kind + " " + p.ID
			}
			return jsonReply(map[string]any{"note": in.Prior}), nil
		}
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(in.SourceNote, seed.ID) || !strings.Contains(in.SourceNote, old.ID) {
			t.Fatal(in)
		}
		if finished["recall_result"] == 0 {
			return dreamLookup(map[string]any{"id": old.ID}), nil
		}
		return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", ID: old.ID, SourceIDs: []string{next.ID}}}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	got := memoryStoreRead(t, s, actor.ID, now())[story]
	if !slices.Equal(got.SourceIDs, []string{seed.ID, next.ID}) || finished["source_message"] != 1 || finished["entry_index"] != 1 || finished["recall_result"] != 1 {
		t.Fatal(got.SourceIDs, finished)
	}
}
