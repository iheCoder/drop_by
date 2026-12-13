package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"drop_by/internal/dropby/model/openai"
	"drop_by/internal/dropby/tools/web"
)

// 此时本次调用的实际接入点已经确定，工具历史和计数请求还没构造。
// 只替换有权搜索的成员的 query 能力。原始目录保留给下一次调用或备用模型，
// 所以同一次行动从 OpenAI 切到 Gemini 时，仍可通过本地 web 发起搜索。
func (m *modelCall) routeWebSearch(defs []ToolDefinition) ([]ToolDefinition, error) {
	s := m.Config.Search
	if s.Provider != "openai" {
		return defs, nil
	}
	native := m.nativeWebEnabled()
	if !native && m.Config.Models.Providers[s.OpenAI.Provider].apiKey != "" {
		return defs, nil
	}
	for i, d := range defs {
		if d.Function.Name != "web" {
			continue
		}
		params, _ := d.Function.Parameters.(map[string]any)
		props, _ := params["properties"].(map[string]any)
		if props["query"] == nil {
			return defs, nil
		}
		if native {
			reserve, err := openai.WebReserve(m.Options["max_tool_calls"])
			if err != nil {
				return nil, err
			}
			m.webReserve = reserve
			client := m.backend.(*openai.Client)
			client.WebSearch = s.OpenAI.Tool
			if client.WebSearch == nil {
				client.WebSearch = map[string]any{}
			}
		}
		// 主模型已自带搜索，或本次无法使用独立搜索，均不再声明本地 query。
		defs = slices.Clone(defs)
		if props["url"] != nil {
			defs[i] = web.Definition(s.FetchProvider, false, true)
		} else {
			defs = slices.Delete(defs, i, i+1)
		}
		break
	}
	return defs, nil
}

// 托管搜索已经在生成时执行并随该响应结算。只登记实际发生的动作，
// 不能走 Execute 再次联网，也不能伪造 function_call_output。完整协议项
// 继续留在原生历史，工具记录让动态和 read_tool_result 也能找到同一份材料。
func (m *modelCall) recordNativeWeb(ctx context.Context, response modelResult, bill usageReservation) error {
	if m.webReserve == 0 {
		return nil
	}
	owner, _ := ctx.Value(usageCallKey{}).(usageCall)
	if owner.member == "" {
		return nil
	}
	calls, err := openai.WebCalls(response.Message.ResponseItems)
	if err != nil {
		return err
	}
	for i, call := range calls {
		id := call.ID
		if id == "" {
			id = fmt.Sprintf("%d/%d", bill.id, i)
		}
		action := call.Action
		args := map[string]any{"type": action.Type}
		if action.Type == "search" {
			if len(action.Queries) > 0 {
				args["queries"] = action.Queries
				args["query"] = strings.Join(action.Queries, " · ")
			} else if action.Query != "" {
				args["query"] = action.Query
			}
		} else {
			args["url"] = action.URL
			if action.Type == "find_in_page" {
				args["pattern"] = action.Pattern
			}
		}
		results := call.Results
		if len(results) == 0 {
			results = action.Sources
		}
		at := now()
		run := ToolRun{WorkID: owner.work, MemberID: owner.member, ConversationID: owner.room, Name: "web", CallID: "openai/" + id,
			Status: "succeeded", CreatedAt: at, Arguments: json.RawMessage(asJSON(args)),
			Result: asJSON(map[string]any{"provider": "openai", "response": call.Raw, "results": results, "retrieved_at": at, "reused": false})}
		if call.Status != "completed" {
			run.Status = "failed"
		}
		if _, err := m.Store.beginToolRun(&run); err != nil {
			return fmt.Errorf("保存 OpenAI 网页动作 %s 失败：%w", id, err)
		}
	}
	return nil
}
