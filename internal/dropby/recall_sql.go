package dropby

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"strings"

	"modernc.org/sqlite"
)

// SQL 可以自行投影、关联和聚合。列名与行分开保存，重复列名、NULL 和字段顺序都能回读。
type recallTable struct {
	Columns         []string `json:"columns"`
	Rows            [][]any  `json:"rows"`
	ContextSnapshot string   `json:"user_context_snapshot,omitempty"`
}

func (s *Store) queryRecallSQL(ctx context.Context, query string) (recallTable, error) {
	var table recallTable
	// 独立只读连接直接查询业务库。成员给出的 SQL 不经过快捷筛选，也不复制或改写表。
	path, err := filepath.Abs(s.path)
	if err != nil {
		return table, err
	}
	source := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", source.String())
	if err != nil {
		return table, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return table, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return table, err
	}
	defer tx.Rollback()
	// 保持原有撤回语义。标记和读取的用户了解来自同一个数据库快照。
	snapshot, err := recallContextSnapshot(ctx, tx)
	if err != nil {
		return table, err
	}
	readsContext := false
	err = conn.Raw(func(driverConn any) error {
		return driverConn.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, name, col, schema, trigger string) sqlite.AuthorizerReturnCode {
			if action == sqlite.AuthRead && (name == "user_understandings" || strings.HasPrefix(name, "user_memory_")) {
				readsContext = true
			}
			return recallSQLAccess(action, name, col, schema, trigger)
		})
	})
	if err != nil {
		return table, err
	}
	// 查询结束后先移除本次回调，避免把宿主自己的事务回滚也当成成员 SQL。
	defer conn.Raw(func(driverConn any) error {
		return driverConn.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(nil)
	})
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return table, fmt.Errorf("recall SQL 查询失败：%w", err)
	}
	defer rows.Close()
	if table.Columns, err = rows.Columns(); err != nil {
		return table, err
	}
	table.Rows = [][]any{}
	for rows.Next() {
		values := make([]any, len(table.Columns))
		ptrs := make([]any, len(values))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err = rows.Scan(ptrs...); err != nil {
			return table, err
		}
		// JSON 不能编码 SQLite 的无穷浮点值。保留其可读表示，其余值保留原类型。
		for i, v := range values {
			if f, ok := v.(float64); ok && math.IsInf(f, 0) {
				values[i] = fmt.Sprint(f)
			}
		}
		table.Rows = append(table.Rows, values)
	}
	if readsContext {
		table.ContextSnapshot = snapshot
	}
	return table, rows.Err()
}

func recallSQLAccess(action sqlite.AuthorizerActionCode, table, function, schema, _ string) sqlite.AuthorizerReturnCode {
	switch action {
	case sqlite.AuthSelect, sqlite.AuthRecursive:
		return sqlite.AuthorizerOK
	case sqlite.AuthRead:
		// 禁止经由只读 SQL 将图片原始二进制 BLOB 或加密编辑状态直接读入模型文本上下文。
		if strings.EqualFold(table, "generated_images") &&
			(strings.EqualFold(function, "data") || strings.EqualFold(function, "encrypted_edit_state")) {
			return sqlite.AuthorizerDeny
		}
		return sqlite.AuthorizerOK
	case sqlite.AuthPragma:
		// 允许查看数据库结构，包括带表名或索引名的 PRAGMA。
		switch strings.ToLower(table) {
		case "table_info", "table_xinfo", "table_list", "index_info", "index_list", "index_xinfo", "foreign_key_list", "foreign_key_check", "integrity_check", "quick_check":
			return sqlite.AuthorizerOK
		}
		if function == "" {
			return sqlite.AuthorizerOK
		}
	case sqlite.AuthFunction:
		if !strings.EqualFold(function, "load_extension") {
			return sqlite.AuthorizerOK
		}
	}
	return sqlite.AuthorizerDeny
}

const recallSQLHint = "查询范围、筛选和分页由 SQL 决定。要读全这次查询结果，填 length=-1。"
