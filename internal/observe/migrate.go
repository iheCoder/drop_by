package observe

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"

	"drop_by/internal/shortid"
)

type MigrationReport struct{ Checked, Changed, ImageCopies, CardDeliveries, UnmatchedCards int }

// 只读业务库；快照和历史卡片投递在测光库的一个事务内改写。任何图片对不上或
// 解压后有一个字节差异就回滚。数据库文件的备份和 VACUUM 由部署步骤显式执行。
func MigrateSnapshots(chat, trace *sql.DB) (report MigrationReport, err error) {
	tx, err := trace.Begin()
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT p.step_id, coalesce(s.kind IN ('model','compact') OR (s.kind='request' AND s.name='input_tokens'),0)
		FROM snapshots p LEFT JOIN steps s ON s.id=p.step_id ORDER BY p.rowid`)
	if err != nil {
		return report, err
	}
	type source struct {
		id     string
		images bool
	}
	var list []source
	for rows.Next() {
		var item source
		if err = rows.Scan(&item.id, &item.images); err != nil {
			rows.Close()
			return report, err
		}
		list = append(list, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return report, err
	}
	rows.Close()
	verify := func(message string, pos int, encoded string) error {
		var original []byte
		if err := chat.QueryRow("SELECT data FROM message_images WHERE message_id=? AND position=?", message, pos).Scan(&original); err != nil {
			return fmt.Errorf("找不到原图 %s/%d: %w", message, pos, err)
		}
		if encoded == "" {
			return nil
		} // 旧模型快照已是占位符，只需确认原图仍可取回。
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || !bytes.Equal(raw, original) {
			return fmt.Errorf("快照图片与原消息不一致 %s/%d", message, pos)
		}
		report.ImageCopies++
		return nil
	}
	for _, item := range list {
		var fields [2]any
		if err = tx.QueryRow("SELECT input,output FROM snapshots WHERE step_id=?", item.id).Scan(&fields[0], &fields[1]); err != nil {
			return report, err
		}
		changed := false
		for i, old := range fields {
			body, err := unpackSnapshot(old)
			if err != nil {
				return report, fmt.Errorf("快照 %s: %w", item.id, err)
			}
			if i == 0 && item.images {
				ref, err := referenceSnapshotImages([]byte(body), verify)
				if err != nil {
					return report, fmt.Errorf("快照 %s: %w", item.id, err)
				}
				changed = string(ref) != body
				body = string(ref)
			}
			if _, packed := old.([]byte); packed && !(i == 0 && changed) {
				continue
			}
			fields[i] = packSnapshot(body)
			if _, packed := fields[i].([]byte); packed {
				changed = true
			}
			decoded, err := unpackSnapshot(fields[i])
			if err != nil || decoded != body {
				return report, fmt.Errorf("快照 %s 的字段 %d 未能无损还原", item.id, i)
			}
		}
		if changed {
			if _, err = tx.Exec("UPDATE snapshots SET input=?, output=? WHERE step_id=?", fields[0], fields[1], item.id); err != nil {
				return report, err
			}
			report.Changed++
		}
		report.Checked++
	}
	if err = backfillCardDeliveries(chat, tx, &report); err != nil {
		return report, err
	}
	return report, tx.Commit()
}

// 实际卡片的消息、作者、工作和已保存的开卡回执必须吻合。参与同一张卡的
// 其他工具步骤不会因此变成投递，已记录的一条消息也不会再补一次。
func backfillCardDeliveries(chat *sql.DB, tx *sql.Tx, report *MigrationReport) error {
	rows, err := chat.Query(`SELECT m.id,m.conversation_id,m.work_id,m.author_id,m.created_at FROM messages m JOIN message_cards c ON c.message_id=m.id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, room, work, author, at string
		if err := rows.Scan(&id, &room, &work, &author, &at); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM steps WHERE kind='message' AND status IN ('sent','reused') AND business_id=? AND target_conversation_id=?)`, id, room).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		candidates, err := tx.Query(`SELECT s.id,p.output FROM steps s JOIN runs r ON r.id=s.run_id JOIN snapshots p ON p.step_id=s.id
			WHERE r.work_id=? AND coalesce(nullif(s.member_id,''),r.member_id)=? AND s.kind='tool' AND s.name='chat_card' AND s.status='succeeded' ORDER BY s.seq`, work, author)
		if err != nil {
			return err
		}
		var origin string
		for candidates.Next() {
			var step string
			var raw any
			if err := candidates.Scan(&step, &raw); err != nil {
				candidates.Close()
				return err
			}
			out, err := unpackSnapshot(raw)
			if err != nil {
				candidates.Close()
				return err
			}
			var receipt struct {
				MessageID string `json:"message_id"`
			}
			if json.Unmarshal([]byte(out), &receipt) == nil && receipt.MessageID == id {
				origin = step
				break
			}
		}
		if err := candidates.Err(); err != nil {
			candidates.Close()
			return err
		}
		candidates.Close()
		if origin == "" {
			report.UnmatchedCards++
			continue
		}
		_, err = tx.Exec(`INSERT INTO steps(id,run_id,call_id,parent_id,kind,name,status,summary,business_id,member_id,conversation_id,target_conversation_id,started_at,ended_at,seq)
			SELECT ?,run_id,call_id,parent_id,'message','send_message','sent','根据已发布的卡片和开卡回执补记',?,?,conversation_id,?,?,?,seq FROM steps WHERE id=?`,
			shortid.Random("step"), id, author, room, at, at, origin)
		if err != nil {
			return err
		}
		report.CardDeliveries++
	}
	return rows.Err()
}
