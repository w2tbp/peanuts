package channel

import "strings"

// SplitMarkdown splits text into chunks no longer than limit runes. It is
// markdown-aware: fenced code blocks stay closed (reopened across splits) and
// tables repeat their header row when they must be broken. Packing prefers
// blank-line paragraph boundaries, then sentence boundaries, then hard cuts.
func SplitMarkdown(text string, limit int) []string {
	if limit <= 0 {
		limit = 4500
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if runeLen(text) <= limit {
		return []string{text}
	}

	var units []string
	for _, b := range parseBlocks(text) {
		if runeLen(b.text) <= limit {
			units = append(units, b.text)
			continue
		}
		units = append(units, splitBlock(b, limit)...)
	}

	var out []string
	var cur strings.Builder
	curLen := 0
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
			curLen = 0
		}
	}
	for _, u := range units {
		u = strings.Trim(u, "\n")
		if u == "" {
			continue
		}
		if runeLen(u) > limit {
			// Defensive: splitBlock should guarantee this, but never emit oversize.
			flush()
			for _, piece := range hardSplit(u, limit) {
				out = append(out, piece)
			}
			continue
		}
		n := runeLen(u)
		if curLen == 0 {
			cur.WriteString(u)
			curLen = n
			continue
		}
		if curLen+2+n <= limit {
			cur.WriteString("\n\n")
			cur.WriteString(u)
			curLen += 2 + n
			continue
		}
		flush()
		cur.WriteString(u)
		curLen = n
	}
	flush()
	return out
}

type block struct {
	text      string
	fenced    bool
	fenceOpen string // e.g. "```go"
	fenceClose string
	tableHead string // header + separator lines
}

func parseBlocks(text string) []block {
	lines := strings.Split(text, "\n")
	var blocks []block
	i := 0
	for i < len(lines) {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			i++
			continue
		}
		if fence, ok := fenceMarker(line); ok {
			start := i
			i++
			for i < len(lines) {
				if f, ok2 := fenceMarker(lines[i]); ok2 && strings.HasPrefix(f, fence[:3]) {
					i++
					break
				}
				i++
			}
			chunkLines := lines[start:i]
			head := chunkLines[0]
			closeLine := fence
			if len(chunkLines) > 1 {
				if f, ok2 := fenceMarker(chunkLines[len(chunkLines)-1]); ok2 && strings.HasPrefix(f, fence[:3]) {
					closeLine = chunkLines[len(chunkLines)-1]
				} else {
					// Unterminated fence: close it ourselves.
					closeLine = fence[:3]
				}
			}
			blocks = append(blocks, block{
				text:       strings.Join(chunkLines, "\n"),
				fenced:     true,
				fenceOpen:  head,
				fenceClose: closeLine,
			})
			continue
		}
		if isTableLine(line) {
			start := i
			for i < len(lines) && isTableLine(lines[i]) {
				i++
			}
			tblLines := lines[start:i]
			head := tblLines[0]
			if len(tblLines) >= 2 && isTableSeparator(tblLines[1]) {
				head = tblLines[0] + "\n" + tblLines[1]
			}
			blocks = append(blocks, block{text: strings.Join(tblLines, "\n"), tableHead: head})
			continue
		}
		start := i
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			if _, ok := fenceMarker(lines[i]); ok && i > start {
				break
			}
			if isTableLine(lines[i]) && i > start {
				break
			}
			i++
		}
		blocks = append(blocks, block{text: strings.Join(lines[start:i], "\n")})
	}
	return blocks
}

func fenceMarker(line string) (string, bool) {
	t := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
		f := t[:3]
		rest := t[3:]
		// Only markers made of the same fence char count.
		for _, r := range rest {
			if r == rune(f[0]) {
				continue
			}
			return t, true
		}
		return f, true
	}
	return "", false
}

func isTableLine(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "|") && strings.Count(t, "|") >= 2
}

func isTableSeparator(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "|") {
		return false
	}
	inner := strings.Trim(t, "|")
	if inner == "" {
		return false
	}
	for _, cell := range strings.Split(inner, "|") {
		cell = strings.TrimSpace(cell)
		if cell == "" {
			return false
		}
		for _, r := range cell {
			if r != '-' && r != ':' && r != ' ' {
				return false
			}
		}
		if !strings.ContainsRune(cell, '-') {
			return false
		}
	}
	return true
}

func splitBlock(b block, limit int) []string {
	switch {
	case b.fenced:
		return splitFence(b, limit)
	case b.tableHead != "":
		return splitTable(b, limit)
	default:
		return splitPlain(b.text, limit)
	}
}

func splitFence(b block, limit int) []string {
	lines := strings.Split(b.text, "\n")
	inner := lines[1:]
	if len(inner) > 0 {
		if _, ok := fenceMarker(inner[len(inner)-1]); ok {
			inner = inner[:len(inner)-1]
		}
	}
	prefix := b.fenceOpen + "\n"
	suffix := "\n" + b.fenceClose
	budget := limit - runeLen(prefix) - runeLen(suffix)
	if budget < 16 {
		return hardSplit(b.text, limit)
	}
	type chunk []string
	var chunks []chunk
	var cur []string
	curLen := 0
	flush := func() {
		if len(cur) > 0 {
			chunks = append(chunks, cur)
			cur = nil
			curLen = 0
		}
	}
	for _, ln := range inner {
		l := runeLen(ln)
		if l > budget {
			flush()
			for _, piece := range hardSplit(ln, budget) {
				chunks = append(chunks, chunk{piece})
			}
			continue
		}
		extra := l
		if curLen > 0 {
			extra++
		}
		if curLen+extra > budget {
			flush()
			extra = l
		}
		cur = append(cur, ln)
		curLen += extra
	}
	flush()
	out := make([]string, 0, len(chunks))
	for _, c := range chunks {
		out = append(out, prefix+strings.Join(c, "\n")+suffix)
	}
	return out
}

func splitTable(b block, limit int) []string {
	lines := strings.Split(b.text, "\n")
	headCount := 0
	if len(lines) >= 2 && isTableSeparator(lines[1]) {
		headCount = 2
	} else {
		headCount = 1
	}
	head := strings.Join(lines[:headCount], "\n")
	rows := lines[headCount:]
	if runeLen(head) >= limit-1 {
		return hardSplit(b.text, limit)
	}
	budget := limit - runeLen(head) - 1
	var out []string
	var cur []string
	curLen := 0
	flush := func() {
		if len(cur) > 0 {
			out = append(out, head+"\n"+strings.Join(cur, "\n"))
			cur = nil
			curLen = 0
		}
	}
	for _, row := range rows {
		l := runeLen(row)
		if l > budget {
			flush()
			for _, piece := range hardSplit(row, budget) {
				out = append(out, head+"\n"+piece)
			}
			continue
		}
		extra := l
		if curLen > 0 {
			extra++
		}
		if curLen+extra > budget {
			flush()
			extra = l
		}
		cur = append(cur, row)
		curLen += extra
	}
	flush()
	if len(out) == 0 {
		return []string{head}
	}
	return out
}

func splitPlain(s string, limit int) []string {
	rs := []rune(s)
	var out []string
	i := 0
	for i < len(rs) {
		if len(rs)-i <= limit {
			out = append(out, strings.TrimRight(string(rs[i:]), "\n"))
			break
		}
		window := rs[i : i+limit]
		cut := -1
		for j := len(window) - 1; j >= 0; j-- {
			switch window[j] {
			case '\n', '。', '！', '？', '.', '!', '?', ';', '；':
				cut = j + 1
			case ' ', '，', ',':
				if cut == -1 {
					cut = j + 1
				}
			}
			if cut > limit/2 {
				break
			}
		}
		if cut <= 0 {
			cut = limit
		}
		piece := strings.TrimSpace(string(rs[i : i+cut]))
		if piece != "" {
			out = append(out, piece)
		}
		i += cut
	}
	return out
}

func hardSplit(s string, limit int) []string {
	if limit <= 0 {
		limit = 1
	}
	rs := []rune(s)
	var out []string
	for len(rs) > 0 {
		n := limit
		if n > len(rs) {
			n = len(rs)
		}
		out = append(out, string(rs[:n]))
		rs = rs[n:]
	}
	return out
}

func runeLen(s string) int { return len([]rune(s)) }
