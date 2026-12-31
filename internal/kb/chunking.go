package kb

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// chapterHeaderRe matches common Chinese novel chapter headings at line start.
var chapterHeaderRe = regexp.MustCompile(`(?m)^[ \t]*(第([0-9一二三四五六七八九十百千万零两〇]+)[章回节卷][^\r\n]*)`)

type chapterSection struct {
	num   int
	title string
	body  string
}

// SplitDocument splits raw UTF-8 document text into chapter-aware overlapping
// chunks. When no chapter heading is recognized, the whole text is placed in
// chapter 0. Whitespace-only chunks are omitted.
func SplitDocument(text string, chunkSize, chunkOverlap int) (chunks []Chunk, totalChapters int) {
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}
	if chunkOverlap < 0 {
		chunkOverlap = 0
	}
	if chunkOverlap >= chunkSize {
		chunkOverlap = chunkSize / 5
	}

	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.TrimPrefix(normalized, "\uFEFF") // strip UTF-8 BOM
	if strings.TrimSpace(normalized) == "" {
		return nil, 0
	}

	sections := splitChapters(normalized)
	chapterNums := make(map[int]bool, len(sections))
	idx := 0
	for _, sec := range sections {
		secChunks := splitChapterBody(sec.body, chunkSize, chunkOverlap)
		if len(secChunks) == 0 {
			continue
		}
		if sec.num > 0 {
			chapterNums[sec.num] = true
		}
		for _, body := range secChunks {
			chunks = append(chunks, Chunk{
				ChapterNum:   sec.num,
				ChapterTitle: sec.title,
				ChunkIndex:   idx,
				Text:         body,
			})
			idx++
		}
	}
	return chunks, len(chapterNums)
}

func splitChapters(text string) []chapterSection {
	matches := chapterHeaderRe.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return []chapterSection{{num: 0, title: "", body: text}}
	}

	var sections []chapterSection
	// Keep any preface text before the first chapter heading as chapter 0.
	if prefix := strings.TrimSpace(text[:matches[0][0]]); prefix != "" {
		sections = append(sections, chapterSection{
			num:   0,
			title: "",
			body:  prefix,
		})
	}

	seq := 0
	for i, m := range matches {
		seq++
		heading := strings.TrimSpace(text[m[2]:m[3]])
		numToken := text[m[4]:m[5]]
		chNum := parseChapterNumber(numToken)
		if chNum <= 0 {
			chNum = seq
		}
		bodyStart := m[1]
		bodyEnd := len(text)
		if i+1 < len(matches) {
			bodyEnd = matches[i+1][0]
		}
		body := strings.TrimSpace(text[bodyStart:bodyEnd])
		if body == "" {
			continue
		}
		sections = append(sections, chapterSection{
			num:   chNum,
			title: heading,
			body:  body,
		})
	}
	return sections
}

func splitChapterBody(body string, chunkSize, chunkOverlap int) []string {
	rawParas := strings.Split(body, "\n")
	var paras []string
	for _, p := range rawParas {
		p = strings.TrimSpace(p)
		if p != "" {
			paras = append(paras, p)
		}
	}
	if len(paras) == 0 {
		return nil
	}

	// Expand any oversized paragraph into smaller units on sentence/dialogue
	// boundaries before packing.
	var units []string
	for _, p := range paras {
		if utf8.RuneCountInString(p) <= chunkSize {
			units = append(units, p)
			continue
		}
		units = append(units, splitLongParagraph(p, chunkSize)...)
	}

	var out []string
	var cur []string
	curRunes := 0

	flush := func() {
		if len(cur) == 0 {
			return
		}
		joined := strings.TrimSpace(strings.Join(cur, "\n"))
		if joined != "" {
			out = append(out, joined)
		}
	}

	for _, u := range units {
		uRunes := utf8.RuneCountInString(u)
		if len(cur) == 0 {
			cur = append(cur, u)
			curRunes = uRunes
			continue
		}
		if curRunes+1+uRunes <= chunkSize {
			cur = append(cur, u)
			curRunes += 1 + uRunes
			continue
		}

		// Flush current chunk and seed next chunk with tail overlap.
		prevJoined := strings.TrimSpace(strings.Join(cur, "\n"))
		flush()
		cur = cur[:0]
		curRunes = 0

		if chunkOverlap > 0 && prevJoined != "" {
			tail := overlapTail(prevJoined, chunkOverlap)
			if tail != "" {
				tailRunes := utf8.RuneCountInString(tail)
				// Only prepend overlap if adding the next unit stays within a
				// reasonable bound; otherwise still include overlap so adjacent
				// chunks preserve context.
				if tailRunes+1+uRunes <= chunkSize+chunkOverlap {
					cur = append(cur, tail)
					curRunes = tailRunes
				}
			}
		}
		cur = append(cur, u)
		if curRunes > 0 {
			curRunes += 1 + uRunes
		} else {
			curRunes = uRunes
		}
	}
	flush()
	return out
}

// splitLongParagraph splits a paragraph longer than maxRunes along sentence or
// dialogue boundaries whenever possible.
func splitLongParagraph(p string, maxRunes int) []string {
	runes := []rune(p)
	if len(runes) <= maxRunes {
		return []string{p}
	}
	var out []string
	start := 0
	for start < len(runes) {
		rem := len(runes) - start
		if rem <= maxRunes {
			seg := strings.TrimSpace(string(runes[start:]))
			if seg != "" {
				out = append(out, seg)
			}
			break
		}
		end := start + maxRunes
		// Look backwards in the second half of the window for a sentence or
		// dialogue boundary.
		minSplit := start + maxRunes/2
		splitAt := -1
		for i := end - 1; i >= minSplit; i-- {
			if isSentenceBoundary(runes[i]) {
				// Include closing quote right after punctuation if present.
				j := i + 1
				if j < len(runes) && isClosingQuote(runes[j]) {
					j++
				}
				splitAt = j
				break
			}
		}
		if splitAt <= start {
			splitAt = end
		}
		seg := strings.TrimSpace(string(runes[start:splitAt]))
		if seg != "" {
			out = append(out, seg)
		}
		start = splitAt
		for start < len(runes) && unicode.IsSpace(runes[start]) {
			start++
		}
	}
	return out
}

// overlapTail returns up to maxOverlap runes from the end of s, preferring to
// start at a newline or sentence boundary to avoid slicing mid-dialogue.
func overlapTail(s string, maxOverlap int) string {
	runes := []rune(s)
	if len(runes) <= maxOverlap {
		return strings.TrimSpace(s)
	}
	start := len(runes) - maxOverlap
	// Prefer a newline or sentence boundary in the first half of the overlap.
	searchEnd := start + maxOverlap/2
	if searchEnd > len(runes) {
		searchEnd = len(runes)
	}
	for i := start; i < searchEnd; i++ {
		if runes[i] == '\n' {
			cand := strings.TrimSpace(string(runes[i+1:]))
			if cand != "" {
				return cand
			}
		}
	}
	for i := start; i < searchEnd; i++ {
		if isSentenceBoundary(runes[i]) {
			j := i + 1
			if j < len(runes) && isClosingQuote(runes[j]) {
				j++
			}
			cand := strings.TrimSpace(string(runes[j:]))
			if cand != "" {
				return cand
			}
		}
	}
	return strings.TrimSpace(string(runes[start:]))
}

func isSentenceBoundary(r rune) bool {
	switch r {
	case '。', '！', '？', '；', '.', '!', '?', ';', '\n':
		return true
	}
	return false
}

func isClosingQuote(r rune) bool {
	switch r {
	case '”', '」', '』', '’', '"', '\'', '）', ')':
		return true
	}
	return false
}

// parseChapterNumber parses Arabic digits or Chinese numerals (up to 99,999).
func parseChapterNumber(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	digits := map[rune]int{
		'零': 0, '〇': 0,
		'一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
		'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
	}
	units := map[rune]int{
		'十': 10, '百': 100, '千': 1000, '万': 10000,
	}
	total := 0
	section := 0
	cur := 0
	hasDigit := false
	for _, r := range s {
		if d, ok := digits[r]; ok {
			cur = d
			hasDigit = true
			continue
		}
		if u, ok := units[r]; ok {
			if u == 10000 {
				section += cur
				if section == 0 {
					section = 1
				}
				total += section * u
				section = 0
				cur = 0
				hasDigit = false
			} else {
				if cur == 0 && !hasDigit {
					cur = 1 // e.g. "十二" -> 1*10 + 2
				}
				section += cur * u
				cur = 0
				hasDigit = false
			}
			continue
		}
		return 0
	}
	return total + section + cur
}
