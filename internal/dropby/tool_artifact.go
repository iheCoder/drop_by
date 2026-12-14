package dropby

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"drop_by/internal/dropby/tools/artifact"
)

func (u *toolUse) save(a artifact.SaveArgs) (any, error) {
	draft := Artifact{ID: a.ID, Title: a.Title, Content: a.Content, Format: a.Format, Version: a.BaseVersion}
	return u.box.saveArtifact(u.ctx, u.room, u.member, u.work, draft, a.Edits...)
}

func (t *Toolbox) saveArtifact(ctx context.Context, c Conversation, m Member, w Work, a Artifact, edits ...artifact.Edit) (any, error) {
	newArtifact := a.ID == ""
	if newArtifact {
		a.ID = t.Store.ids.New("artifact")
	}
	a.ConversationID, a.MemberID, a.SourceID, a.CreatedAt = c.ID, m.ID, w.SourceID, now()
	err := t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if newArtifact {
			a.Version = 1
			if a.Format == "" {
				a.Format = "markdown"
			}
			if len(edits) > 0 {
				return fmt.Errorf("局部修改需要原作品 id")
			}
		} else {
			// 旧调用省略依据时只接受初稿，不能把迟到的整稿当成基于最新内容的修改。
			if a.Version == 0 {
				a.Version = 1
			}
			old, err := artifactBase(tx, a.ID, c.ID, m.ID, a.Version)
			if err != nil {
				return err
			}
			if a.Format == "" {
				a.Format = old.Format
			}
			if a.Title == "" {
				a.Title = old.Title
			}
			if len(edits) > 0 {
				if a.Content != "" {
					return fmt.Errorf("请提供完整 content 或局部 edits 其中一种")
				}
				a.Content, err = artifact.ApplyEdits(old.Content, edits)
				if err != nil {
					return err
				}
			}
			a.Version++
		}
		if strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.Content) == "" {
			return fmt.Errorf("成果需要有效标题和完整内容")
		}
		if a.Format != "markdown" && a.Format != "html" {
			return fmt.Errorf("成果格式只支持 markdown 或 html")
		}
		return insertArtifact(tx, a)
	})
	if err != nil {
		return nil, err
	}
	// 成员可能从独立浏览器直接打开回执，使用本机 HTTP 服务的配置地址。
	return artifact.Receipt("http://"+t.Config.Address, a.ID, a.Title, a.Format, a.Version), nil
}
