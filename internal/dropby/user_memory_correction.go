package dropby

import (
	"context"
	"database/sql"
	"slices"
)

// 被撤销的是对证据的解释。把原判断、撤销理由和新旧出处留给后台复查，
// 不把用户否定过的说法写成另一项特质，也不封禁这些依据将来可能支持的其他结论。
type userMemoryCorrection struct {
	ID              string   `json:"id"`
	Rejected        string   `json:"rejected"`
	Reason          string   `json:"reason,omitempty"`
	OriginalSources []string `json:"original_source_ids,omitempty"`
	BasedOn         []string `json:"based_on,omitempty"`
	SourceIDs       []string `json:"correction_source_ids,omitempty"`
}

type storedMemoryCorrection struct {
	userMemoryCorrection
	Evidence []string `json:"original_evidence"` // 撤销当时的原始依据组合，后来补证不会改写它。
}

func saveMemoryCorrection(ctx context.Context, tx *sql.Tx, old UserUnderstanding, change UserMemoryChange, index map[string]UserUnderstanding) error {
	note := userMemoryCorrection{ID: old.ID, Rejected: old.Body, Reason: change.Reason,
		OriginalSources: old.SourceIDs, BasedOn: old.BasedOn, SourceIDs: change.SourceIDs}
	_, err := tx.ExecContext(ctx, "INSERT INTO user_memory_corrections(id,data) VALUES(?,?)",
		old.ID, asJSON(storedMemoryCorrection{note, evidenceLeaves(old, index)}))
	return err
}

// 本人遗忘旧判断、基础条目或聊天出处时，附在那些依据上的纠正也一起撤出。
func forgetMemoryCorrectionLinks(ctx context.Context, tx *sql.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `WITH forgotten(id) AS (SELECT value FROM json_each(?))
		DELETE FROM user_memory_corrections WHERE id IN forgotten OR EXISTS (
			SELECT value FROM json_each(data,'$.original_evidence')
			UNION SELECT value FROM json_each(data,'$.based_on')
			UNION SELECT value FROM json_each(data,'$.correction_source_ids')
			INTERSECT SELECT id FROM forgotten)`, asJSON(ids))
	return err
}

// 只在本次送达了有关条目或原话时，附带当时为何撤销。索引翻页或按 ID 回读
// 都从实际交付的这一页重新匹配，不做关键词匹配或语义裁决。
func (in userMemoryReviewInput) relatedCorrections(notes []storedMemoryCorrection, entries map[string]UserUnderstanding) []userMemoryCorrection {
	if len(notes) == 0 {
		return nil
	}
	seen := map[string]bool{}
	if in.Excerpt != nil {
		seen[in.Excerpt.ID] = true
	}
	for _, group := range [][]userMemoryMessage{in.New, in.Before, in.Sources} {
		for _, m := range group {
			seen[m.ID] = true
		}
	}
	markEntry := func(u UserUnderstanding) {
		seen[u.ID] = true
		for _, id := range u.SourceIDs {
			seen[id] = true
		}
		for _, id := range u.BasedOn {
			seen[id] = true
		}
	}
	for _, u := range in.Entries {
		markEntry(u)
	}
	for _, u := range in.Index {
		markEntry(entries[u.ID])
	}
	var relevant []userMemoryCorrection
	visible := func(id string) bool { return seen[id] }
	for _, note := range notes {
		if slices.ContainsFunc(note.Evidence, visible) || slices.ContainsFunc(note.BasedOn, visible) || slices.ContainsFunc(note.SourceIDs, visible) {
			relevant = append(relevant, note.userMemoryCorrection)
		}
	}
	return relevant
}
