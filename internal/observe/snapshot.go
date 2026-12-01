package observe

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
)

// SQLite 的 TEXT 保留短文本和旧快照。只有无损压缩确实更小的长字段才存成
// BLOB。输入和输出可以分别在请求开始和结束时写入。
func packSnapshot(text string) any {
	if len(text) < 4096 {
		return text
	}
	var data bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&data, gzip.BestSpeed)
	_, _ = io.WriteString(writer, text)
	_ = writer.Close()
	if data.Len() >= len(text) {
		return text
	}
	return data.Bytes()
}

func unpackSnapshot(value any) (string, error) {
	switch raw := value.(type) {
	case string:
		return raw, nil
	case []byte:
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return "", err
		}
		defer reader.Close()
		text, err := io.ReadAll(reader)
		return string(text), err
	default:
		return "", fmt.Errorf("未知的测光快照格式 %T", value)
	}
}
