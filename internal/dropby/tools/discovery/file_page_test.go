package discovery

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 与整份文本按字符切片的语义比较，尤其验证缓冲区边界、合法替代字符、
// 直到文件尾才出现无效 UTF-8 的情形，以及 base64 组内偏移和填充。
func TestSkillFilePages(t *testing.T) {
	skill := Skill{Name: "test", Root: t.TempDir()}
	for _, tc := range []struct {
		name, data string
		binary     bool
	}{
		{"空文件", "", false},
		{"多字节字符", strings.Repeat("x", 4095) + "鲸🐋\ufffd\r\n尾", false},
		{"末尾才发现二进制", strings.Repeat("x", 12000) + "\xff", true},
		{"末尾一个等号", "\x80\x00", true},
		{"末尾两个等号", "\xff", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(skill.Root, "SKILL.md"), []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			text := tc.data
			if tc.binary {
				text = base64.StdEncoding.EncodeToString([]byte(tc.data))
			}
			chars := []rune(text)
			for _, offset := range []int{0, 1, 2, 3, 4094, 4095, len(chars) - 3, len(chars) - 1, len(chars), len(chars) + 1, -1} {
				for _, limit := range []*int{nil, new(1), new(5), new(0)} {
					page, err := skill.Read(LoadArgs{Offset: offset, Limit: limit})
					if offset < 0 || offset > len(chars) || limit != nil && *limit <= 0 {
						if err == nil {
							t.Fatal("越界或无效页长未报错", offset)
						}
						continue
					}
					end := len(chars)
					if limit != nil {
						end = min(end, offset+*limit)
					}
					if err != nil || page["content"] != string(chars[offset:end]) || page["next_offset"] != end || page["has_more"] != (end < len(chars)) || (page["encoding"] == "base64") != tc.binary {
						t.Fatalf("读取范围 %d 到 %d 不符，错误 %v", offset, end, err)
					}
				}
			}
		})
	}
}
