package extension

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	mcpProtocolVersion = "2025-03-26"

	maxToolPages      = 20
	maxTools          = 500
	maxToolResultRune = 12000
)

// RPCError is a JSON-RPC error object returned by the MCP server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if len(e.Data) > 0 && string(e.Data) != "null" {
		msg := fmt.Sprintf("JSON-RPC 错误 %d: %s", e.Code, e.Message)
		data := strings.TrimSpace(string(e.Data))
		if len(data) > 200 {
			data = data[:200] + "…"
		}
		if data != "" {
			msg += " (" + data + ")"
		}
		return msg
	}
	return fmt.Sprintf("JSON-RPC 错误 %d: %s", e.Code, e.Message)
}

// HTTPError is a non-2xx Streamable HTTP response without a JSON-RPC error.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body)
}

type jsonRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type jsonRPCNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcConn interface {
	Call(ctx context.Context, method string, params any, out any) error
	Notify(ctx context.Context, method string, params any) error
	Close() error
}

type initResult struct {
	ProtocolVersion string          `json:"protocolVersion"`
	Capabilities    json.RawMessage `json:"capabilities"`
	ServerInfo      json.RawMessage `json:"serverInfo"`
}

type listToolsResult struct {
	Tools      []rawMCPTool `json:"tools"`
	NextCursor string       `json:"nextCursor"`
}

type rawMCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type toolCallResult struct {
	Content           []toolContent   `json:"content"`
	IsError           bool            `json:"isError"`
	StructuredContent json.RawMessage `json:"structuredContent"`
}

type toolContent struct {
	Type     string        `json:"type"`
	Text     string        `json:"text"`
	MimeType string        `json:"mimeType"`
	Data     string        `json:"data"`
	URI      string        `json:"uri"`
	Name     string        `json:"name"`
	Resource *toolResource `json:"resource"`
}

type toolResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
	Blob     string `json:"blob"`
}

func decodeRPCResponse(resp *jsonRPCResponse, out any) error {
	if resp == nil {
		return errors.New("空的 JSON-RPC 响应")
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out == nil {
		return nil
	}
	if len(resp.Result) == 0 || string(resp.Result) == "null" {
		return nil
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		return fmt.Errorf("解析响应失败: %w", err)
	}
	return nil
}

func hasRPCID(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func idMatches(raw json.RawMessage, want int64) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n == want
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return f == float64(want)
	}
	return false
}

func listAllTools(ctx context.Context, conn rpcConn) ([]mcpTool, error) {
	var out []mcpTool
	seenNames := map[string]bool{}
	seenCursors := map[string]bool{}
	cursor := ""
	for page := 0; ; page++ {
		if page >= maxToolPages {
			return nil, errors.New("工具清单分页过多")
		}
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var res listToolsResult
		if err := conn.Call(ctx, "tools/list", params, &res); err != nil {
			return nil, fmt.Errorf("获取工具清单失败: %w", err)
		}
		for _, t := range res.Tools {
			name := strings.TrimSpace(t.Name)
			if name == "" || seenNames[name] {
				continue
			}
			seenNames[name] = true
			if len(out) >= maxTools {
				return nil, fmt.Errorf("扩展暴露的工具超过上限（%d 个）", maxTools)
			}
			schema := t.InputSchema
			if len(schema) == 0 || string(schema) == "null" {
				schema = json.RawMessage(`{"type":"object"}`)
			} else {
				var check map[string]any
				if err := json.Unmarshal(schema, &check); err != nil {
					return nil, fmt.Errorf("工具 %s 的 inputSchema 不是合法的 JSON 对象", name)
				}
			}
			desc := strings.TrimSpace(t.Description)
			if utf8.RuneCountInString(desc) > 2000 {
				desc = string([]rune(desc)[:2000]) + "…"
			}
			out = append(out, mcpTool{
				Name:        name,
				Description: desc,
				InputSchema: append(json.RawMessage(nil), schema...),
			})
		}
		if res.NextCursor == "" {
			return out, nil
		}
		if seenCursors[res.NextCursor] {
			return nil, errors.New("工具清单分页游标重复")
		}
		seenCursors[res.NextCursor] = true
		cursor = res.NextCursor
	}
}

func assignQualifiedNames(extName string, tools []mcpTool) []mcpTool {
	used := map[string]bool{}
	for i := range tools {
		name := uniqueQualifiedName(extName, tools[i].Name, used)
		used[name] = true
		tools[i].Qualified = name
	}
	return tools
}

func formatToolResult(res toolCallResult) (string, bool) {
	parts := make([]string, 0, len(res.Content))
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		case "resource":
			if c.Resource != nil {
				if c.Resource.Text != "" {
					parts = append(parts, c.Resource.Text)
				} else if c.Resource.URI != "" {
					parts = append(parts, "[资源 "+c.Resource.URI+"]")
				} else {
					parts = append(parts, "[资源]")
				}
			}
		case "resource_link":
			label := c.Name
			if label == "" {
				label = c.URI
			}
			if label != "" {
				parts = append(parts, "[资源链接 "+label+"]")
			} else {
				parts = append(parts, "[资源链接]")
			}
		case "image":
			if c.MimeType != "" {
				parts = append(parts, "[图片 "+c.MimeType+"]")
			} else {
				parts = append(parts, "[图片]")
			}
		case "audio":
			if c.MimeType != "" {
				parts = append(parts, "[音频 "+c.MimeType+"]")
			} else {
				parts = append(parts, "[音频]")
			}
		default:
			if c.Text != "" {
				parts = append(parts, c.Text)
			} else if c.Type != "" {
				parts = append(parts, "["+c.Type+"]")
			}
		}
	}
	text := strings.Join(parts, "\n")
	if text == "" && len(res.StructuredContent) > 0 && string(res.StructuredContent) != "null" {
		text = strings.TrimSpace(string(res.StructuredContent))
	}
	if text == "" {
		if res.IsError {
			text = "（扩展返回错误，无详细信息）"
		} else {
			text = "（扩展未返回文本内容）"
		}
	}
	if utf8.RuneCountInString(text) > maxToolResultRune {
		text = string([]rune(text)[:maxToolResultRune]) + "\n…（结果过长已截断）"
	}
	return text, res.IsError
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max]) + "…"
}
