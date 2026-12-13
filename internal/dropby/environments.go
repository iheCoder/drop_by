package dropby

import (
	"context"
	"encoding/json"
	"errors"

	"drop_by/internal/dropby/tools/workspace"
	"drop_by/internal/shortid"
)

// 选用已有版本时只添加软件的搜索路径，工作文件和个人设置仍属于调用成员。
func (u *toolUse) buildEnvironment(a workspace.BuildArgs) (any, error) {
	if a.Name == "" || a.Setup == "" {
		return nil, errors.New("需要名称和安装脚本")
	}
	i := installation{ID: shortid.Random("pkg"), Kind: "environment", Name: a.Name, Source: "local", MemberID: u.member.ID}
	spec := managedSpec{Description: a.Description}
	i.Origin = "macOS"
	details, cleanup, err := u.preparePackage(i, &spec, a.Setup, a.Verify)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	i.Version = i.ID
	i.CreatedAt = now()
	i.spec = asJSON(spec)
	result, err := u.activate(i, a.Update, false, details)
	if err != nil {
		u.evidence = json.RawMessage(asJSON(details))
	}
	return result, err
}

// 环境是一组已准备好的依赖，搜索结果指明真正的执行工具和选择参数。
func (s *Store) environments(ctx context.Context) ([]capabilityCard, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.name,COALESCE(json_extract(i.spec,'$.description'),'') FROM managed_capabilities m JOIN capability_installs i ON i.id=m.install_id WHERE m.enabled=1 AND m.kind='environment' AND json_extract(i.spec,'$.directory') IS NOT NULL ORDER BY i.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cards []capabilityCard
	for rows.Next() {
		var name, description string
		if err := rows.Scan(&name, &description); err != nil {
			return nil, err
		}
		cards = append(cards, capabilityCard{ID: "environment:" + name, Name: name, Kind: "tool", Description: description + "。用 run_command 的 environment 参数选择 " + name})
	}
	return cards, rows.Err()
}
