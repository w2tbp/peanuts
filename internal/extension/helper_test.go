package extension

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

type helperRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func helperWrite(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	os.Stdout.Write(append(data, '\n'))
}

func helperReply(id json.RawMessage, result any) {
	helperWrite(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func helperError(id json.RawMessage, code int, msg string) {
	helperWrite(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
}

// TestMCPHelperProcess is not a real test: when PEANUTS_MCP_HELPER=1 it acts
// as a stdio MCP server used by extension tests.
func TestMCPHelperProcess(t *testing.T) {
	if os.Getenv("PEANUTS_MCP_HELPER") != "1" {
		return
	}
	fmt.Fprintln(os.Stderr, "helper: started")
	if os.Getenv("PEANUTS_MCP_HELPER_NOISE") == "1" {
		fmt.Fprintln(os.Stdout, "helper log line before json")
	}
	mode := os.Getenv("PEANUTS_MCP_HELPER_MODE")
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req helperRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		if len(strings.TrimSpace(string(req.ID))) == 0 || string(req.ID) == "null" {
			// Notification such as notifications/initialized.
			continue
		}
		switch req.Method {
		case "initialize":
			if mode == "initfail" {
				helperError(req.ID, -32000, "helper init failed")
				continue
			}
			helperReply(req.ID, map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": "helper", "version": "1.0.0"},
			})
		case "tools/list":
			var params struct {
				Cursor string `json:"cursor"`
			}
			if len(req.Params) > 0 {
				_ = json.Unmarshal(req.Params, &params)
			}
			if mode == "listfail" {
				helperError(req.ID, -32001, "helper list failed")
				continue
			}
			if params.Cursor == "" {
				helperReply(req.ID, map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "echo",
							"description": "echo text",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"message": map[string]any{"type": "string"},
								},
								"required": []string{"message"},
							},
						},
						map[string]any{
							"name":        "fail",
							"description": "always fails",
							"inputSchema": map[string]any{"type": "object"},
						},
					},
					"nextCursor": "page-2",
				})
			} else if params.Cursor == "page-2" {
				helperReply(req.ID, map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "env",
							"description": "shows env and pid",
							"inputSchema": map[string]any{"type": "object"},
						},
						map[string]any{
							"name":        "mixed",
							"description": "mixed content",
							"inputSchema": map[string]any{"type": "object"},
						},
						map[string]any{
							"name":        "slow",
							"description": "sleeps",
							"inputSchema": map[string]any{"type": "object"},
						},
					},
				})
			} else {
				helperReply(req.ID, map[string]any{"tools": []any{}})
			}
		case "tools/call":
			var params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &params); err != nil {
				helperError(req.ID, -32602, "bad params")
				continue
			}
			switch params.Name {
			case "echo":
				msg, _ := params.Arguments["message"].(string)
				helperReply(req.ID, map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "echo:" + msg}},
				})
			case "fail":
				helperReply(req.ID, map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "failed!"}},
					"isError": true,
				})
			case "env":
				helperReply(req.ID, map[string]any{
					"content": []any{map[string]any{
						"type": "text",
						"text": fmt.Sprintf("pid=%d token=%s greeting=%s", os.Getpid(), os.Getenv("TOKEN"), os.Getenv("GREETING")),
					}},
				})
			case "mixed":
				helperReply(req.ID, map[string]any{
					"content": []any{
						map[string]any{"type": "text", "text": "first"},
						map[string]any{"type": "image", "mimeType": "image/png", "data": "aGVsbG8="},
						map[string]any{"type": "resource", "resource": map[string]any{"uri": "file://x", "text": "res"}},
						map[string]any{"type": "resource_link", "uri": "https://example.com/a", "name": "link"},
					},
				})
			case "slow":
				time.Sleep(5 * time.Second)
				helperReply(req.ID, map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "slow done"}},
				})
			default:
				helperError(req.ID, -32602, "unknown tool: "+params.Name)
			}
		default:
			helperError(req.ID, -32601, "method not found: "+req.Method)
		}
	}
	os.Exit(0)
}
