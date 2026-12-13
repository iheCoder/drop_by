package dropby

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// 命中点离首屏很远。两侧故意混入其他会话和旧额度提示，确保窗内相邻的是
// 当前聊天可见消息，向上、向下接页时也不依赖全局序号连续。
func TestMessageContextAndBidirectionalPages(t *testing.T) {
	s, room, m := fixture(t)
	other, err := s.CreateConversation("另一个群", "group", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(NewEngine(s, nil, testConfig()))
	path := "/api/conversations/" + room.ID
	id := func(i int) string { return fmt.Sprintf("context_%d", i) }
	err = s.Guard(room.ID, room.Revision, func(tx *sql.Tx) error {
		for i := range 181 {
			message := userMessage(room, "原聊天")
			message.ID = id(i)
			if err := insertMessage(tx, message); err != nil {
				return err
			}
			if i == 59 || i == 60 || i == 108 {
				if err := insertMessage(tx, userMessage(other, "其他聊天")); err != nil {
					return err
				}
				hidden := Message{ID: "budget_" + id(i), ConversationID: room.ID, AuthorID: "system", Body: "旧额度", CreatedAt: now()}
				if err := insertMessage(tx, hidden); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	read := func(query string, first, last int, earlier, later bool) chatMessagePage {
		t.Helper()
		res := requestChat(t, h, "GET", path+query, "", 200)
		var page chatMessagePage
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if page.Messages == nil || len(page.Messages) != last-first+1 || page.HasEarlier != earlier || page.HasLater != later {
			t.Fatalf("%s 返回 %d 条，更早 %v，更新 %v", query, len(page.Messages), page.HasEarlier, page.HasLater)
		}
		for i, msg := range page.Messages {
			if msg.ID != id(first+i) {
				t.Fatalf("%s 第 %d 条应为 %s，得到 %s", query, i, id(first+i), msg.ID)
			}
		}
		return page
	}

	// 预览和打开原会话两条路径应读回同一段原文。向前补到会话起点，
	// 向后翻满 60 条还未到末尾，最后一页和末尾之后都要正确终止。
	read("/messages?around="+id(60), 30, 90, true, true)
	window := read("?activity=paged&around="+id(60), 30, 90, true, true)
	read(fmt.Sprintf("/messages?before=%d", window.Messages[0].Seq), 0, 29, false, false)
	next := read(fmt.Sprintf("/messages?after=%d", window.Messages[60].Seq), 91, 150, false, true)
	tail := read(fmt.Sprintf("/messages?after=%d", next.Messages[59].Seq), 151, 180, false, false)
	read(fmt.Sprintf("/messages?after=%d", tail.Messages[29].Seq), 181, 180, false, false)

	// 历史第一条 seq=1 仍要包含目标本身。隐藏记录或其他群的 ID 不能
	// 退回最新页，避免给出看似跳转成功、实际与命中无关的内容。
	read("/messages?around="+id(0), 0, 30, false, true)
	read("/messages?around="+id(180), 150, 180, true, false)
	requestChat(t, h, "GET", path+"/messages?around=budget_"+id(59), "", 404)
	requestChat(t, h, "GET", "/api/conversations/"+other.ID+"?activity=paged&around="+id(60), "", 404)
}

// 投票结果在预览和上下翻页时遵循同一展示规则，真人投票后重新定位能读到最新结果。
func TestMessageContextPollVisibility(t *testing.T) {
	s, room, m := fixture(t)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	base := "/api/conversations/" + room.ID + "/messages"
	first, poll := userMessage(room, "前文"), userMessage(room, "去哪里")
	choice := 1
	poll.Card = &ChatCard{Kind: "poll", Options: []string{"山里", "海边"}, Reveal: "统计结果", Entries: []CardEntry{{ActorID: m.ID, Option: &choice}}}
	if err := s.Guard(room.ID, room.Revision, func(tx *sql.Tx) error {
		if err := insertMessage(tx, first); err != nil {
			return err
		}
		return insertMessage(tx, poll)
	}); err != nil {
		t.Fatal(err)
	}

	read := func(query string, voted bool) int64 {
		t.Helper()
		var page chatMessagePage
		res := requestChat(t, h, "GET", base+query, "", 200)
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || len(page.Messages) == 0 {
			t.Fatal("未读到投票", err)
		}
		card := page.Messages[len(page.Messages)-1].Card
		if card == nil || len(card.Options) != 2 {
			t.Fatal("缺少投票选项")
		}
		if !voted && (len(card.Entries) > 0 || card.Reveal != "") {
			t.Fatal("提前展示票数或揭晓内容")
		}
		if voted && (len(card.Entries) != 2 || card.Reveal != "统计结果") {
			t.Fatal("投票后缺少结果")
		}
		return page.Messages[0].Seq
	}
	seq := read("?around="+poll.ID, false)
	after := fmt.Sprintf("?after=%d", seq)
	read(after, false)
	requestChat(t, h, "PUT", base+"/"+poll.ID+"/card-entry", `{"option":0}`, 200)
	read("?around="+poll.ID, true)
	read(after, true)
}
