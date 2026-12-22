package dropby

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// 标记提交成功才允许进入供应商调用，包括 WebSocket 上的每次新响应。
func (s *Store) sending(call usageReservation) error {
	res, err := s.db.Exec(`UPDATE usage_calls SET send_phase='possible' WHERE id=? AND status='running' AND send_phase='prepared'`, call.id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return fmt.Errorf("请求 %d 无法进入发送阶段", call.id)
	}
	return err
}

type usageReceipt struct {
	Cost    int64
	Tokens  responseUsage
	Outcome string
}

// 先留下可重放的凭据。崩溃发生在两次提交之间时，启动扫描用同一份凭据补齐总账。
func (s *Store) settleCall(call usageReservation, actual int64, usage responseUsage, outcome string) error {
	return s.recordReceipt(call, usageReceipt{actual, usage, outcome}, "")
}

func (s *Store) recordReceipt(call usageReservation, receipt usageReceipt, reason string) error {
	_, err := s.db.Exec(`UPDATE usage_calls SET receipt=?, failure_reason=CASE WHEN failure_reason='' THEN ? ELSE failure_reason END
	WHERE id=? AND status!='settled' AND receipt=''`, asJSON(receipt), reason, call.id)
	if err != nil {
		return err
	}
	return s.reconcileUsage(call.id, "", false)
}

func (s *Store) finishUsageCall(call usageReservation, reason string, failed bool) {
	if err := s.reconcileUsage(call.id, reason, failed); err != nil {
		slog.Error("请求结账失败，留待补账", "call_id", call.id, "error", err)
	}
	s.usageMu.Lock()
	delete(s.activeUsage, call.id)
	s.usageMu.Unlock()
}

// 单笔明细与原日期、原归属的预算汇总在同一事务内变更。已结算的回调可安全重复。
// 未知账允许用匹配到原编号的可信凭据更正；普通扫描不碰已经结束的未知账。
func (s *Store) reconcileUsage(id int64, reason string, failed bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var day, status, phase, raw string
	var reserved int64
	var autonomous bool
	err = tx.QueryRow(`SELECT day,status,send_phase,receipt,reserved_micros,autonomous FROM usage_calls WHERE id=?`, id).Scan(&day, &status, &phase, &raw, &reserved, &autonomous)
	if err != nil || status == "settled" {
		return err
	}
	var receipt usageReceipt
	switch {
	case raw != "":
		reason = "" // 已保存的回执提供结算结果，不给它编造故障。
		if err = json.Unmarshal([]byte(raw), &receipt); err != nil {
			return err
		}
	case phase == "prepared":
		receipt.Outcome = "not_sent"
	case status == "unknown":
		return nil
	default:
		_, err = tx.Exec(`UPDATE usage_calls SET status='unknown',outcome=CASE WHEN ? THEN 'failed' ELSE outcome END,failure_reason=CASE WHEN failure_reason='' THEN ? ELSE failure_reason END WHERE id=?`, failed, reason, id)
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	autoDelta := int64(0)
	if autonomous {
		autoDelta = receipt.Cost - reserved
	}
	u := receipt.Tokens
	if _, err = tx.Exec(settleDailyUsage, reserved, receipt.Cost, autoDelta, u.InputTokens, u.OutputTokens, reserved, day); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE usage_calls SET status='settled',outcome=?,cost_micros=?,input_tokens=?,output_tokens=?,cached_tokens=?,cache_write_tokens=?,reasoning_tokens=?,
	failure_reason=CASE WHEN failure_reason='' THEN ? ELSE failure_reason END WHERE id=?`, receipt.Outcome, receipt.Cost, u.InputTokens, u.OutputTokens, u.InputDetails.CachedTokens, u.InputDetails.CacheWriteTokens, u.OutputDetails.ReasoningTokens, reason, id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// 零截止时间表示重启。运行中先按时间筛选候选，再核对这笔调用是否仍有人负责。
// 活跃登记一直保留到响应解析和结账结束，所以慢响应和慢写库都不会被扫描接走。
func (s *Store) scanUsage(before time.Time) error {
	query := `SELECT id FROM usage_calls WHERE status='running' OR (status='unknown' AND receipt!='')`
	var args []any
	reason := "进程中断，未完成结算"
	if !before.IsZero() {
		query = `SELECT id FROM usage_calls WHERE (status='running' OR (status='unknown' AND receipt!='')) AND julianday(started_at)<=julianday(?)`
		args = append(args, before.Format(time.RFC3339Nano))
		reason = "处理已结束，未留下结算结果"
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range ids {
		s.usageMu.Lock()
		active := s.activeUsage[id]
		s.usageMu.Unlock()
		if !active {
			if err = s.reconcileUsage(id, reason, false); err != nil {
				return fmt.Errorf("补账请求 %d：%w", id, err)
			}
		}
	}
	return nil
}

// 旧进程的模型请求可能已执行；如果把同一工作直接排回队列，调度器仍会重发。
// 先复用普通的工作收尾，再补账。两步之间再次停机也可以安全继续。
func (s *Store) recoverUsageAtStartup() error {
	// 费用已转未知、工作失败状态却尚未保存，也属于同一个中断窗口。
	// 用领取次数区分同一事项随后由用户恢复的执行，旧失败不影响新一轮。
	rows, err := s.db.Query(`SELECT ` + workColumns + ` FROM work w WHERE status='running' AND EXISTS (
	SELECT 1 FROM usage_calls u WHERE u.work_id=w.id AND u.work_attempt=w.attempts AND u.send_phase='possible'
	AND (u.status='running' OR (u.status='unknown' AND u.outcome='failed' AND u.purpose NOT IN ('search','read_page','image_generation')
	AND u.id=(SELECT max(last.id) FROM usage_calls last WHERE last.work_id=w.id AND last.work_attempt=w.attempts))))`)
	if err != nil {
		return err
	}
	var interrupted []Work
	for rows.Next() {
		w, err := scanWork(rows)
		if err != nil {
			rows.Close()
			return err
		}
		interrupted = append(interrupted, w)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, w := range interrupted {
		if err = s.Finish(w, "failed", "进程中断，请求可能已执行，本次没有自动重发", time.Now()); err != nil {
			return err
		}
	}
	return s.scanUsage(time.Time{})
}

// 失败原因与计费证据分开保存，供应商的错误文字已在请求边界脱敏。
func failureReason(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (m *HTTPModel) releaseUnsent(call usageReservation, err error) error {
	var f *requestFailure
	if errors.As(err, &f) && (f.NotSent || f.ReleaseWithoutUsage()) {
		outcome := "released"
		if f.NotSent {
			outcome = "not_sent"
		}
		if e := m.Store.recordReceipt(call, usageReceipt{Outcome: outcome}, f.Error()); e != nil {
			return &modelAccountingError{e}
		}
	}
	return nil
}
