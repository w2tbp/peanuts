package tool

import (
	"bytes"
	"context"
	"encoding/json"

	"peanuts/internal/auth"
)

// ExtensionToolSource marks tools discovered from an MCP extension.
const ExtensionToolSource = "extension"

// ExtensionCaller invokes an MCP extension tool by its qualified name. It is
// defined here by the consumer and implemented by extension.Manager.
type ExtensionCaller interface {
	CallTool(ctx context.Context, qualifiedName string, args json.RawMessage) (text string, isError bool, err error)
}

// ExtensionTool adapts one MCP extension tool to the Tool interface.
type ExtensionTool struct {
	Extension     string
	ToolName      string
	QualifiedName string
	Desc          string
	InputSchema   json.RawMessage
	ToolTier      auth.Tier
	ToolScopes    []string
	Caller        ExtensionCaller
}

func (t ExtensionTool) Name() string        { return t.QualifiedName }
func (t ExtensionTool) Description() string { return t.Desc }
func (t ExtensionTool) MinTier() auth.Tier  { return t.ToolTier }

func (t ExtensionTool) Schema() json.RawMessage {
	if len(t.InputSchema) == 0 {
		return json.RawMessage(`{"type":"object"}`)
	}
	return append(json.RawMessage(nil), t.InputSchema...)
}

func (t ExtensionTool) Scopes() []string {
	if len(t.ToolScopes) == 0 {
		return []string{"both"}
	}
	return append([]string(nil), t.ToolScopes...)
}

// ToolSource lets admin views label extension-provided tools.
func (t ExtensionTool) ToolSource() (kind, extension string) {
	return ExtensionToolSource, t.Extension
}

func (t ExtensionTool) Execute(ctx context.Context, call Call) (Result, error) {
	args := bytes.TrimSpace(call.Args)
	if len(args) == 0 {
		args = []byte("{}")
	}
	var obj map[string]any
	if err := json.Unmarshal(args, &obj); err != nil || obj == nil {
		return Result{Text: "扩展工具参数必须是 JSON 对象", IsError: true}, nil
	}
	if t.Caller == nil {
		return Result{Text: "扩展调用器不可用", IsError: true}, nil
	}
	text, isErr, err := t.Caller.CallTool(ctx, t.QualifiedName, args)
	if err != nil {
		return Result{Text: "扩展调用失败：" + err.Error(), IsError: true}, nil
	}
	return Result{Text: text, IsError: isErr}, nil
}
