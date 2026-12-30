package interaction

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"peanuts/internal/channel"
)

const (
	buttonLabelMax = 10
	buttonsPerRow  = 2
)

// buttonData is the JSON payload carried in action.data. T routes callbacks
// between question and approval flows.
type buttonData struct {
	T string `json:"t"`
	Q string `json:"q,omitempty"`
	I *int   `json:"i,omitempty"`
	D string `json:"d,omitempty"`
	N string `json:"n,omitempty"`
}

func encodeButtonData(d buttonData) string {
	b, _ := json.Marshal(d)
	return string(b)
}

func decodeButtonData(raw string) (buttonData, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return buttonData{}, false
	}
	var d buttonData
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return buttonData{}, false
	}
	if d.T != "question" && d.T != "approval" {
		return buttonData{}, false
	}
	return d, true
}

func buttonLabel(text string) string {
	s := strings.TrimSpace(text)
	r := []rune(s)
	if len(r) > buttonLabelMax {
		return string(r[:buttonLabelMax-1]) + "…"
	}
	return s
}

// buildQuestionKeyboard returns the inline keyboard for single-select
// questions with options, or nil when the user should reply with text.
func buildQuestionKeyboard(q Question) *channel.Keyboard {
	if len(q.Options) == 0 || q.MultiSelect {
		return nil
	}
	rows := make([]channel.KeyboardRow, 0, (len(q.Options)+buttonsPerRow-1)/buttonsPerRow)
	for i := 0; i < len(q.Options); i += buttonsPerRow {
		end := i + buttonsPerRow
		if end > len(q.Options) {
			end = len(q.Options)
		}
		buttons := make([]channel.KeyboardButton, 0, end-i)
		for idx := i; idx < end; idx++ {
			opt := q.Options[idx]
			n := idx
			buttons = append(buttons, channel.KeyboardButton{
				ID: fmt.Sprintf("q-%s-opt-%d", q.ID, idx),
				RenderData: channel.KeyboardRender{
					Label:        buttonLabel(opt.Label),
					VisitedLabel: "✓ 已选",
					Style:        1,
				},
				Action: channel.KeyboardAction{
					Type:       1,
					Permission: channel.KeyboardPermission{Type: 2},
					ClickLimit: 1,
					Data:       encodeButtonData(buttonData{T: "question", Q: q.ID, I: &n}),
				},
				GroupID: "q-" + q.ID,
			})
		}
		rows = append(rows, channel.KeyboardRow{Buttons: buttons})
	}
	return &channel.Keyboard{Content: channel.KeyboardContent{Rows: rows}}
}

// formatQuestion renders one question as QQ markdown. withButtons controls
// only the footer hint; the numbered options always stay in the body so a
// keyboard failure can fall back to numbered text replies.
func formatQuestion(q Question, withButtons bool) string {
	var lines []string
	if header := strings.TrimSpace(q.Header); header != "" {
		lines = append(lines, "**"+header+"**")
	}
	title := strings.TrimSpace(q.Question)
	if title == "" {
		title = "请回答"
	}
	if q.MultiSelect {
		title += "（可多选）"
	}
	lines = append(lines, title)
	for i, o := range q.Options {
		line := fmt.Sprintf("%d. %s", i+1, strings.TrimSpace(o.Label))
		if desc := strings.TrimSpace(o.Description); desc != "" {
			line += " · " + desc
		}
		lines = append(lines, line)
	}
	lines = append(lines, "")
	switch {
	case len(q.Options) == 0:
		lines = append(lines, "> 💡 直接回复你的回答")
	case q.MultiSelect:
		lines = append(lines, "> 💡 回复多个编号即可多选（如 1,3），或直接输入你的想法")
	case withButtons:
		lines = append(lines, "> 👇 点击下方按钮选择，或回复编号")
	default:
		lines = append(lines, "> 💡 回复编号选择，或直接输入你的想法")
	}
	return strings.Join(lines, "\n")
}

var (
	numericAnswerRe = regexp.MustCompile(`^[\d\s,，、;；./]+$`)
	numberRe        = regexp.MustCompile(`\d+`)
)

// parseAnswer maps a free-text reply to a question answer: numbered picks
// (e.g. "1,3") win for option questions, then exact label matches, then the
// trimmed text becomes a custom answer.
func parseAnswer(q Question, text string) Answer {
	text = strings.TrimSpace(text)
	ans := Answer{ID: q.ID}
	if len(q.Options) > 0 {
		if numericAnswerRe.MatchString(text) {
			var picked []int
			for _, m := range numberRe.FindAllString(text, -1) {
				n, err := strconv.Atoi(m)
				if err != nil || n < 1 || n > len(q.Options) {
					continue
				}
				picked = append(picked, n)
			}
			if len(picked) > 0 {
				if !q.MultiSelect {
					picked = picked[:1]
				}
				seen := make(map[int]bool, len(picked))
				for _, n := range picked {
					if seen[n] {
						continue
					}
					seen[n] = true
					ans.Selected = append(ans.Selected, q.Options[n-1].Label)
				}
				return ans
			}
		}
		for _, o := range q.Options {
			if strings.EqualFold(strings.TrimSpace(o.Label), text) {
				ans.Selected = []string{o.Label}
				return ans
			}
		}
	}
	ans.Custom = text
	return ans
}

func buildApprovalKeyboard(nonce string) *channel.Keyboard {
	return &channel.Keyboard{Content: channel.KeyboardContent{Rows: []channel.KeyboardRow{{
		Buttons: []channel.KeyboardButton{
			{
				ID: "approval-allow",
				RenderData: channel.KeyboardRender{
					Label:        "✅ 允许一次",
					VisitedLabel: "✓ 已允许",
					Style:        1,
				},
				Action: channel.KeyboardAction{
					Type:       1,
					Permission: channel.KeyboardPermission{Type: 2},
					ClickLimit: 1,
					Data:       encodeButtonData(buttonData{T: "approval", D: "allow", N: nonce}),
				},
				GroupID: "approval",
			},
			{
				ID: "approval-deny",
				RenderData: channel.KeyboardRender{
					Label:        "❌ 拒绝",
					VisitedLabel: "✓ 已拒绝",
					Style:        0,
				},
				Action: channel.KeyboardAction{
					Type:       1,
					Permission: channel.KeyboardPermission{Type: 2},
					ClickLimit: 1,
					Data:       encodeButtonData(buttonData{T: "approval", D: "deny", N: nonce}),
				},
				GroupID: "approval",
			},
		},
	}}}}
}

const approvalCommandClip = 500

func formatApproval(req ApprovalRequest) string {
	var b strings.Builder
	b.WriteString("🔐 **执行审批**\n\n")
	b.WriteString("🔧 工具: ")
	b.WriteString(strings.TrimSpace(req.Tool))
	if cmd := strings.TrimSpace(req.Command); cmd != "" {
		b.WriteString("\n\n```\n")
		b.WriteString(clipRunes(cmd, approvalCommandClip))
		b.WriteString("\n```")
	}
	if reason := strings.TrimSpace(req.Reason); reason != "" {
		b.WriteString("\n\n📝 ")
		b.WriteString(reason)
	}
	b.WriteString("\n\n> 👇 点击下方按钮确认是否允许执行（仅主人可确认，一次性有效）")
	return b.String()
}
