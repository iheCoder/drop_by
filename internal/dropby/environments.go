package dropby

import (
	"context"
	"encoding/json"
	"errors"

	"drop_by/internal/dropby/tools/workspace"
	"drop_by/internal/shortid"
)

// 保存可复用的安装过程及镜像。每次构建从基础镜像开始，既不包含成员的
// 工作目录，也不会把临时调试操作固化成其他成员必须接受的状态。
func (u *toolUse) buildEnvironment(a workspace.BuildArgs) (any, error) {
	if a.Name == "" || a.Setup == "" {
		return nil, errors.New("需要名称和安装脚本")
	}
	i := installation{ID: shortid.Random("pkg"), Kind: "environment", Name: a.Name, Source: "docker", MemberID: u.member.ID}
	cfg := u.box.Config.Capabilities.Workspace
	spec := managedSpec{Image: "dropby-env:" + i.ID, Description: a.Description}
	i.Origin = cfg.Base()
	details, err := cfg.Build(u.ctx, spec.Image, a.Setup, a.Verify)
	if err != nil {
		u.evidence = json.RawMessage(asJSON(details))
		return nil, err
	}
	i.Version = details["image_id"].(string)
	i.CreatedAt = now()
	i.spec = asJSON(spec)
	result, err := u.activate(i, a.Update, false, details)
	if err != nil {
		workspace.DiscardImage(spec.Image)
		u.evidence = json.RawMessage(asJSON(details))
	}
	return result, err
}

// 环境是一组已准备好的依赖，搜索结果指明真正的执行工具和选择参数。
func (s *Store) environments(ctx context.Context) ([]capabilityCard, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.name,COALESCE(json_extract(i.spec,'$.description'),'') FROM managed_capabilities m JOIN capability_installs i ON i.id=m.install_id WHERE m.enabled=1 AND m.kind='environment' ORDER BY i.name`)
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
