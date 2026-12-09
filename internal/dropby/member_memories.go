package dropby

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
)

// 资料页只列当前笔记。用更新时间和 ID 一起翻页，同一时刻保存的条目也不会漏掉。
func (a *API) memberMemories(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 24
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n <= 0 || n >= int(^uint(0)>>1) {
			http.Error(w, "无效的分页条数", 400)
			return
		}
		limit = n
	}
	rows, err := a.engine.Store.db.QueryContext(r.Context(), `SELECT id,substr(body,1,160),updated_at FROM memories WHERE member_id=? AND instr(lower(body),lower(?))>0 AND (?='' OR (updated_at,id)<(?,?)) ORDER BY updated_at DESC,id DESC LIMIT ?`, r.PathValue("id"), q.Get("q"), q.Get("before"), q.Get("before"), q.Get("before_id"), limit+1)
	if err != nil {
		a.fail(w, err)
		return
	}
	defer rows.Close()
	type entry struct {
		ID        string `json:"id"`
		Body      string `json:"body"`
		UpdatedAt string `json:"updated_at"`
	}
	entries := []entry{}
	for rows.Next() {
		var m entry
		if err := rows.Scan(&m.ID, &m.Body, &m.UpdatedAt); err != nil {
			a.fail(w, err)
			return
		}
		entries = append(entries, m)
	}
	if err := rows.Err(); err != nil {
		a.fail(w, err)
		return
	}
	more := len(entries) > limit
	if more {
		entries = entries[:limit]
	}
	respond(w, 200, map[string]any{"entries": entries, "more": more})
}

// 读到哪条就展开哪条的本版依据。旧数据即使少了一段出处，仍能查看保存的正文。
func (a *API) memberMemory(w http.ResponseWriter, r *http.Request) {
	member := r.PathValue("id")
	s := a.engine.Store
	m, err := scanMemory(s.db.QueryRowContext(r.Context(), memorySelect+" WHERE m.member_id=? AND m.id=?", member, r.PathValue("memory")))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "这条记忆已不存在", 404)
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	sources := []MemoryEvidence{}
	for _, id := range m.SourceIDs {
		es, err := s.memoryEvidence(member, []string{id}, true)
		if err != nil {
			sources = append(sources, MemoryEvidence{ID: id, Kind: "unavailable"})
			continue
		}
		sources = append(sources, es...)
	}
	respond(w, 200, map[string]any{"memory": m, "sources": sources})
}
