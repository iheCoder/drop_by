package dropby

import (
	"fmt"
	"strings"

	"drop_by/internal/dropby/tools/member"
)

func (u *toolUse) instruction() (any, error) {
	return u.box.applyInstruction(u.ctx, u.room, u.member, u.work, u.call, u.run.ID)
}

// 写入与成功回执在同一事务，恢复时不能再覆盖用户后来的更新。
func (u *toolUse) focus() (any, error) {
	saved, err := u.box.Store.setPersonalFocus(u.ctx, u.room, u.member.ID, u.call.Function.Arguments, u.run.ID)
	u.receiptSaved = err == nil
	return saved, err
}

type rhythmArgs struct {
	Enabled  *bool
	Timezone string
	Set      []wakeWindow `json:"set_windows"`
	Remove   []wakeWindow `json:"remove_windows"`
}

func (u *toolUse) wake(a rhythmArgs) (any, error) {
	return u.box.Store.UpdateWakeRhythm(u.member.ID, wakePatch(a))
}

func (u *toolUse) domain(args member.DomainArgs) (any, error) {
	current, err := u.box.Store.Member(u.member.ID)
	if err != nil {
		return nil, err
	}
	// 一个行动使用同一版身份。编辑后回到最新现场，再决定要读哪项画像。
	if current.ProfileRevision != u.member.ProfileRevision {
		return nil, ErrStale
	}
	domain := strings.TrimSpace(args.Domain)
	for _, profile := range current.DomainProfiles {
		if profile.Domain == domain {
			return map[string]any{"domain": profile.Domain, "profile": profile.Profile, "profile_revision": current.ProfileRevision}, nil
		}
	}
	return nil, fmt.Errorf("没有名为 %q 的领域画像，可查看 self.domain_names", domain)
}
