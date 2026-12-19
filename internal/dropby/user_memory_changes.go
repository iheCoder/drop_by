package dropby

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"
)

// 只有本人和成员写入才产生待复查事件。正文取自下轮目录，删除时也不另存一份。
type userMemoryEvent struct {
	ID       string   `json:"id"`
	Action   string   `json:"action"`
	By       string   `json:"by"`
	At       string   `json:"at"`
	Affected []string `json:"affected_ids,omitempty"`
}

func queueUserMemoryEvent(ctx context.Context, tx *sql.Tx, id, action, by string) error {
	ev := userMemoryEvent{ID: id, Action: action, By: by, At: now()}
	if action != "created" {
		// 删除后直接引用会被接回原始依据，趁引用仍在时找出所有依赖它的判断。
		rows, err := tx.QueryContext(ctx, `WITH RECURSIVE affected(id) AS (
            SELECT ? UNION SELECT u.id FROM user_understandings u, json_each(u.data,'$.based_on') b
            JOIN affected a ON a.id=b.value
        ) SELECT id FROM affected WHERE id<>?`, id, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var child string
			if err := rows.Scan(&child); err != nil {
				return err
			}
			ev.Affected = append(ev.Affected, child)
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO user_memory_pending(data) VALUES(?)", asJSON(ev))
	return err
}

// 合并目标由模型指定。保留它的正文、类型和要求出处，先汇集依据，
// 再由同一次 upsert 按需修订。纯粹的合并不会生成一条“本人曾否定”的纠正。
func prepareMemoryMerges(changes []UserMemoryChange, index map[string]UserUnderstanding, touched map[string]bool) (map[string]string, error) {
	merged := map[string]string{}
	for _, c := range changes {
		if len(c.MergeIDs) == 0 {
			continue
		}
		dst, exists := index[c.ID]
		if c.Action != "upsert" || !exists {
			return nil, fmt.Errorf("%w：合并需要指定保留的已有条目", ErrInvalidUserUnderstanding)
		}
		for _, id := range c.MergeIDs {
			src, ok := index[id]
			if !ok || touched[id] {
				return nil, fmt.Errorf("%w：找不到或重复处理合并条目 %s", ErrInvalidUserUnderstanding, id)
			}
			touched[id] = true
			merged[id] = dst.ID
			dst.SourceIDs = uniqueMemoryIDs(append(dst.SourceIDs, src.SourceIDs...))
			dst.BasedOn = uniqueMemoryIDs(append(dst.BasedOn, src.BasedOn...))
			// 私下告知的依据不能因并入另一条而扩大分享范围。
			dst.OwnerOnly = dst.OwnerOnly || src.OwnerOnly
			srcAt, _ := time.Parse(time.RFC3339, src.ObservedAt)
			dstAt, _ := time.Parse(time.RFC3339, dst.ObservedAt)
			// 本人直接填写的条目可能没有任何聊天出处，保留那次告知的时间。
			if src.OwnerOnly && srcAt.After(dstAt) && !dst.Historical {
				dst.ObservedAt = src.ObservedAt
			}
			srcTime, _ := time.Parse(time.RFC3339, src.CorrectedAt)
			dstTime, _ := time.Parse(time.RFC3339, dst.CorrectedAt)
			if srcTime.After(dstTime) {
				dst.CorrectedAt = src.CorrectedAt
			}
		}
		dst.BasedOn = slices.DeleteFunc(dst.BasedOn, func(base string) bool { return base == dst.ID })
		index[c.ID] = dst
	}
	return merged, nil
}

// 其他判断仍然引用保留项。原条目依赖被合并项时，双方依据已汇集，消除这条自引用。
// 其他间接环交给和普通更新相同的整批引用检查。
func redirectMemoryMerges(next, writes map[string]UserUnderstanding, merged map[string]string) {
	if len(merged) == 0 {
		return
	}
	for id := range merged {
		delete(next, id)
	}
	for id, u := range next {
		revised := false
		var refs []string
		for _, base := range u.BasedOn {
			if target, ok := merged[base]; ok {
				revised = true
				base = target
				if base == id {
					continue
				}
			}
			refs = append(refs, base)
		}
		if !revised {
			continue
		}
		u.BasedOn = uniqueMemoryIDs(refs)
		if _, ok := writes[id]; !ok {
			u.Revision++
		}
		writes[id] = u
		next[id] = u
	}
}
