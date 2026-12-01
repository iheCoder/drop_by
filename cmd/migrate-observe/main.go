// 离线迁移测光快照。聊天库只读，已压缩的快照和已补记的投递可重复核对。
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"log"
	"net/url"
	"path/filepath"

	"drop_by/internal/observe"
)

func openFile(path, mode string) (*sql.DB, error) {
	full, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: full, RawQuery: "mode=" + mode}
	return sql.Open("sqlite", u.String())
}

func main() {
	chatPath := flag.String("chat", "", "聊天 SQLite 文件（只读）")
	tracePath := flag.String("observe", "", "已备份的测光 SQLite 文件")
	flag.Parse()
	if *chatPath == "" || *tracePath == "" {
		log.Fatal("请指定 -chat 和 -observe 文件")
	}
	chat, err := openFile(*chatPath, "ro")
	if err != nil {
		log.Fatal(err)
	}
	defer chat.Close()
	trace, err := openFile(*tracePath, "rw")
	if err != nil {
		log.Fatal(err)
	}
	defer trace.Close()
	report, err := observe.MigrateSnapshots(chat, trace)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("快照 %d，改写 %d，核对原图字节 %d 份，补记卡片投递 %d，找不到对应执行的卡片 %d\n", report.Checked, report.Changed, report.ImageCopies, report.CardDeliveries, report.UnmatchedCards)
}
