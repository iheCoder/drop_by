package dropby

import (
	"os"
	"testing"
)

// 用真实聊天页和 Mac 退出脚本一起测试。只模拟请求和读档的先后次序，保留真实的
// 会话选择、输入框布局、消息提交和 IndexedDB，避免替身函数遮住网页与客户端的差异。
func TestMacSessionBrowser(t *testing.T) {
	s, _, _ := readTestRooms(t)
	session, err := os.ReadFile("../../macOS/Session.js")
	if err != nil {
		t.Fatal(err)
	}
	check, err := os.ReadFile("testdata/mac-session.js")
	if err != nil {
		t.Fatal(err)
	}
	runReaderScript(t, NewEngine(s, nil, testConfig()), "((home)=>{\n"+string(session)+"\n})(location.href);\n"+string(check))
}
