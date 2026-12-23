package dropby

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"drop_by/internal/dropby/tools/browser"
	imgtool "drop_by/internal/dropby/tools/image"
)

func (u *toolUse) generateImage() (any, error) {
	_, byAlias, defaultAlias := u.box.Config.ImageModelOptions()
	if len(byAlias) == 0 {
		return nil, fmt.Errorf("生图功能未配置或接入点缺少密钥")
	}
	req, err := imgtool.Prepare(u.call.Function.Arguments, byAlias, defaultAlias)
	if err != nil {
		return nil, err
	}
	provider, ok := u.box.Config.Models.Providers[req.Option.Provider]
	if !ok || provider.apiKey == "" {
		return nil, fmt.Errorf("生图接入点 %s 未配置密钥", req.Option.Provider)
	}
	price, err := imgtool.PriceForModel(req.Option.Model)
	if err != nil {
		return nil, err
	}

	// 先核对全部参考图与遮罩的访问权限和格式，避免无效输入占用预算或发起外部调用。
	refs := make([]imgtool.ReferenceImage, 0, len(req.Images))
	var firstEditState, firstProvider, firstModel string
	for i, src := range req.Images {
		ref, state, prov, mdl, refErr := u.resolveImageReference(src)
		if refErr != nil {
			return nil, refErr
		}
		if i == 0 {
			firstEditState, firstProvider, firstModel = state, prov, mdl
		}
		refs = append(refs, ref)
	}
	var maskRef *imgtool.ReferenceImage
	if req.Mask != "" {
		m, _, _, _, maskErr := u.resolveImageReference(req.Mask)
		if maskErr != nil {
			return nil, fmt.Errorf("遮罩图片不可用：%w", maskErr)
		}
		if m.MIME != "image/png" {
			return nil, fmt.Errorf("mask 必须为 PNG 图片，当前为 %s", m.MIME)
		}
		maskRef = &m
	}
	// 按 OpenAI 官方连续编辑状态契约核对适用条件：
	// 须为同接入点同模型、n=1、无 mask、且除主图外最多 1 张额外参考图（共 ≤ 2 张）。
	// 不符合时按普通参考图编辑执行，并在回执中如实说明原因。
	editState := ""
	editStateSkipped := ""
	if req.ContinueEdit && len(refs) > 0 && firstEditState != "" {
		switch {
		case firstProvider != req.Option.Provider || firstModel != req.Option.Model:
			editStateSkipped = fmt.Sprintf("更换了模型或接入点（%s/%s → %s/%s），已按普通参考图编辑执行", firstProvider, firstModel, req.Option.Provider, req.Option.Model)
		case req.N != 1:
			editStateSkipped = fmt.Sprintf("连续改图状态仅支持单张输出（n=1），当前 n=%d，已按普通参考图编辑执行", req.N)
		case maskRef != nil:
			editStateSkipped = "使用 mask 时不携带连续改图状态，已按普通参考图编辑执行"
		case len(refs) > 2:
			editStateSkipped = fmt.Sprintf("连续改图状态除主图外最多支持 1 张额外参考图（共 2 张），当前共 %d 张，已按普通参考图编辑执行", len(refs))
		default:
			editState = firstEditState
		}
	}

	reserve := price.ReserveMicros(req.Prompt, len(refs), req.Size, req.Quality, req.N)
	useCtx := withUsageCall(u.ctx, workUsage("image_generation", u.member.ID, u.room, u.work))
	call, err := u.box.Store.reserveCall(useCtx, u.box.Config, reserve, req.Option.Provider, req.Option.Model, "image_generation")
	if err != nil {
		return nil, err
	}
	var finishReason string
	var finishFailed bool
	defer func() {
		u.box.Store.finishUsageCall(call, scrub(finishReason, provider.apiKey), finishFailed)
	}()
	if err = u.box.Store.sending(call); err != nil {
		finishReason, finishFailed = err.Error(), true
		return nil, err
	}

	client := serviceClient(&http.Client{Timeout: u.box.Config.ImageTimeout()})
	resp, execErr := imgtool.ExecuteOpenAI(useCtx, client, provider.BaseURL, provider.apiKey, req, refs, maskRef, editState)
	if execErr != nil && resp.RawResponse != "" {
		raw := json.RawMessage(scrub(resp.RawResponse, provider.apiKey))
		if json.Valid(raw) && len(raw) <= 64<<10 {
			u.evidence = raw
		}
	}

	// 图片交付与费用结算相互独立：即使 usage 缺失或明细异常，只要上游已经返回有效图片，
	// 仍必须落盘交付图片，同时账本保持 unknown 保守预留并标注费用待确认。
	var settledCost int64
	var usageNote string
	settled := false
	if resp.HasUsage {
		actual, costErr := price.CostMicros(resp.Usage, len(refs) > 0)
		if costErr != nil {
			usageNote = costErr.Error()
			finishReason = costErr.Error()
			if execErr != nil {
				finishReason = errors.Join(execErr, costErr).Error()
				finishFailed = true
				return nil, errors.Join(execErr, costErr)
			}
		} else {
			tokens := imageUsageToTokens(resp.Usage)
			outcome := "succeeded"
			if execErr != nil {
				outcome = "failed"
			}
			if recErr := u.box.Store.recordReceipt(call, usageReceipt{Cost: actual, Tokens: tokens, Outcome: outcome}, scrub(failureReason(execErr), provider.apiKey)); recErr != nil {
				finishReason, finishFailed = recErr.Error(), true
				return nil, recErr
			}
			settledCost = actual
			settled = true
			if execErr != nil {
				finishReason, finishFailed = execErr.Error(), true
				return nil, execErr
			}
		}
	} else if execErr != nil {
		finishReason, finishFailed = execErr.Error(), true
		var f *requestFailure
		if errors.As(execErr, &f) && (f.NotSent || f.ReleaseWithoutUsage()) {
			outcome := "released"
			if f.NotSent {
				outcome = "not_sent"
			}
			_ = u.box.Store.recordReceipt(call, usageReceipt{Outcome: outcome}, scrub(f.Error(), provider.apiKey))
		}
		return nil, execErr
	} else {
		usageNote = "上游未返回可信用量 usage，已保留保守预留，费用待确认"
		finishReason = usageNote
	}

	imgEntries := make([]map[string]any, 0, len(resp.Images))
	for _, im := range resp.Images {
		entry := map[string]any{
			"position":       im.Position,
			"url":            generatedImageURL(u.run.ID, im.Position),
			"mime":           im.MIME,
			"width":          im.Width,
			"height":         im.Height,
			"size_bytes":     len(im.Data),
			"has_edit_state": im.EncryptedEditState != "",
		}
		if im.RevisedPrompt != "" {
			entry["revised_prompt"] = im.RevisedPrompt
		}
		if len(im.Extra) > 0 {
			entry["extra"] = im.Extra
		}
		imgEntries = append(imgEntries, entry)
	}
	receipt := map[string]any{
		"generated_image_run_id": u.run.ID,
		"model_alias":            req.Option.Alias,
		"provider":               req.Option.Provider,
		"model":                  req.Option.Model,
		"endpoint":               resp.Endpoint,
		"used_edit_state":        resp.UsedEditState,
		"images":                 imgEntries,
	}
	if editStateSkipped != "" {
		receipt["edit_state_skipped_reason"] = editStateSkipped
	}
	if len(req.Images) > 0 {
		receipt["references"] = req.Images
	}
	if req.Mask != "" {
		receipt["mask"] = req.Mask
	}
	if settled {
		receipt["usage"] = resp.Usage
		receipt["cost_micros"] = settledCost
	} else {
		receipt["cost_status"] = "unconfirmed"
		receipt["usage_note"] = usageNote
	}
	if len(resp.RawMeta) > 0 {
		receipt["raw_meta"] = resp.RawMeta
	}

	// 原图与成功回执在同一事务内落盘；若期间会话修订号变化则拒绝交付过时结果。
	createdAt := now()
	err = u.box.Store.Guard(u.room.ID, u.room.Revision, func(tx *sql.Tx) error {
		if err := insertGeneratedImages(tx, u.run.ID, req.Option.Provider, req.Option.Model, createdAt, resp.Images); err != nil {
			return err
		}
		_, err := tx.ExecContext(u.ctx, `UPDATE tool_runs SET status='succeeded',result=? WHERE id=?`, asJSON(receipt), u.run.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	u.receiptSaved = true
	return receipt, nil
}

func imageUsageToTokens(u imgtool.Usage) responseUsage {
	var out responseUsage
	out.InputTokens = u.InputTokens
	out.OutputTokens = u.OutputTokens
	cached := u.InputDetails.CachedTextTokens + u.InputDetails.CachedImageTokens
	if cached == 0 {
		cached = u.InputDetails.CachedTokens
	}
	out.InputDetails.CachedTokens = cached
	return out
}

// resolveImageReference 按当前成员权限解析站内生成图、聊天上传图、工作区导出图或浏览器截图。
func (u *toolUse) resolveImageReference(source string) (imgtool.ReferenceImage, string, string, string, error) {
	s, member := u.box.Store, u.member.ID
	denied := fmt.Errorf("没有找到可使用的图片 %s，请核对地址及当前成员的访问权限", source)

	if runID, pos, ok := parseGeneratedImageURL(source); ok {
		im, err := s.loadGeneratedImage(u.ctx, runID, pos, member)
		if errors.Is(err, sql.ErrNoRows) {
			return imgtool.ReferenceImage{}, "", "", "", denied
		}
		if err != nil {
			return imgtool.ReferenceImage{}, "", "", "", err
		}
		return imgtool.ReferenceImage{
			Source: source,
			Name:   fmt.Sprintf("%s_%d%s", runID, pos, extForImageMIME(im.MIME)),
			MIME:   im.MIME,
			Data:   im.Data,
		}, im.EditState, im.Provider, im.Model, nil
	}

	// 浏览器截图允许直接传 tool_run_id。
	if strings.HasPrefix(source, "tool_") && !strings.Contains(source, "/") {
		run, err := s.readableToolRun(member, source)
		if err != nil || run.Name != "browser" {
			return imgtool.ReferenceImage{}, "", "", "", denied
		}
		raw := run.Result
		var failed struct {
			Browser json.RawMessage `json:"browser"`
		}
		if json.Unmarshal([]byte(raw), &failed) == nil && len(failed.Browser) > 0 {
			raw = string(failed.Browser)
		}
		mimeType, data, err := browser.Screenshot(run.ID, raw)
		if err != nil {
			return imgtool.ReferenceImage{}, "", "", "", fmt.Errorf("无法读取浏览器截图 %s：%w", source, err)
		}
		return imgtool.ReferenceImage{Source: source, Name: run.ID + extForImageMIME(mimeType), MIME: mimeType, Data: data}, "", "", "", nil
	}

	parsed, err := url.ParseRequestURI(source)
	if err != nil || parsed.IsAbs() {
		return imgtool.ReferenceImage{}, "", "", "", denied
	}
	parts := strings.Split(strings.TrimPrefix(parsed.Path, "/api/"), "/")

	// 工作区导出的位图快照也可作为参考图输入。
	if len(parts) == 2 && parts[0] == "workspace-files" {
		item, reader, err := s.workspaceExport(u.ctx, parts[1], member)
		if errors.Is(err, sql.ErrNoRows) {
			return imgtool.ReferenceImage{}, "", "", "", denied
		}
		if err != nil {
			return imgtool.ReferenceImage{}, "", "", "", err
		}
		data, err := io.ReadAll(io.LimitReader(reader, 20<<20+1))
		if err != nil {
			return imgtool.ReferenceImage{}, "", "", "", err
		}
		if len(data) > 20<<20 {
			return imgtool.ReferenceImage{}, "", "", "", fmt.Errorf("参考图片 %s 超过 20 MB", source)
		}
		mimeType, _, _, err := imgtool.DecodeImage(data)
		if err != nil {
			return imgtool.ReferenceImage{}, "", "", "", fmt.Errorf("工作区文件 %s 不是有效的 PNG、JPEG 或 WebP 图片", source)
		}
		return imgtool.ReferenceImage{Source: source, Name: item.Name, MIME: mimeType, Data: data}, "", "", "", nil
	}

	// 聊天上传图片。
	var room, msgID, posText string
	switch {
	case len(parts) == 3 && parts[0] == "chat-images":
		msgID, posText = parts[1], parts[2]
	case len(parts) == 6 && parts[0] == "conversations" && parts[2] == "messages" && parts[4] == "images":
		room, msgID, posText = parts[1], parts[3], parts[5]
	default:
		return imgtool.ReferenceImage{}, "", "", "", denied
	}
	pos, err := strconv.Atoi(posText)
	if err != nil || pos < 0 {
		return imgtool.ReferenceImage{}, "", "", "", denied
	}
	var name, mimeType string
	var data []byte
	err = s.db.QueryRowContext(u.ctx, `SELECT i.name,i.mime,i.data FROM message_images i
		JOIN messages m ON m.id=i.message_id JOIN participants p ON p.conversation_id=m.conversation_id
		WHERE p.member_id=? AND i.message_id=? AND i.position=? AND (?='' OR m.conversation_id=?)`,
		member, msgID, pos, room, room).Scan(&name, &mimeType, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return imgtool.ReferenceImage{}, "", "", "", denied
	}
	if err != nil {
		return imgtool.ReferenceImage{}, "", "", "", err
	}
	return imgtool.ReferenceImage{Source: source, Name: name, MIME: mimeType, Data: data}, "", "", "", nil
}

func extForImageMIME(m string) string {
	switch m {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	default:
		return ".png"
	}
}
