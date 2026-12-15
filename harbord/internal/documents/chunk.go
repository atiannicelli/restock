package documents

import (
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	chunkTokens   = 800
	overlapTokens = 100
)

type chunk struct {
	Page int
	Text string
}

// segment is a piece of text that is packed into chunks whole.
type segment struct {
	page  int
	text  string
	words int
	chars int
	// join goes before the segment when it follows another in a chunk.
	join string
}

func newSegment(page int, text, join string) segment {
	return segment{page: page, text: text, words: len(strings.Fields(text)), chars: utf8.RuneCountInString(text), join: join}
}

func tokenCount(words, chars int) float64 {
	return math.Max(float64(words)*1.3, float64(chars)/4)
}

// tokens approximates a token count: the larger of words×1.3 and characters/4.
func tokens(s string) float64 {
	return tokenCount(len(strings.Fields(s)), utf8.RuneCountInString(s))
}

func estimateTokens(s string) int { return int(math.Ceil(tokens(s))) }

// measure returns the word and character counts of segs joined into one chunk.
func measure(segs []segment) (words, chars int) {
	for i, s := range segs {
		words += s.words
		chars += s.chars
		if i > 0 {
			chars += utf8.RuneCountInString(s.join)
		}
	}
	return words, chars
}

var reParagraph = regexp.MustCompile(`\n[ \t]*\n+`)

// chunkPages splits text into chunks of about target tokens with about overlap tokens repeated between neighbours.
// It breaks at paragraphs, then lines, then sentences, then words, and splits words longer than a chunk.
func chunkPages(pages []pageText, target, overlap int) []chunk {
	var segs []segment
	for _, p := range pages {
		splitText(p.Page, p.Text, float64(target), 0, "\n\n", &segs)
	}
	return pack(segs, float64(target), float64(overlap))
}

var levelJoin = []string{"\n\n", "\n", " ", " ", ""}

func splitText(page int, text string, target float64, level int, join string, out *[]segment) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if tokens(text) <= target || level >= len(levelJoin) {
		*out = append(*out, newSegment(page, text, join))
		return
	}
	var parts []string
	switch level {
	case 0:
		parts = reParagraph.Split(text, -1)
	case 1:
		parts = strings.Split(text, "\n")
	case 2:
		parts = splitSentences(text)
	case 3:
		parts = strings.Fields(text)
	case 4:
		parts = splitRunes(text, int(target*4)-4)
	}
	if len(parts) <= 1 {
		splitText(page, text, target, level+1, join, out)
		return
	}
	for i, p := range parts {
		j := levelJoin[level]
		if i == 0 {
			j = join
		}
		splitText(page, p, target, level+1, j, out)
	}
}

func splitSentences(s string) []string {
	var out []string
	start := 0
	runes := []rune(s)
	pos := 0
	for i, r := range runes {
		size := utf8.RuneLen(r)
		if (r == '.' || r == '!' || r == '?' || r == '。') && i+1 < len(runes) && unicode.IsSpace(runes[i+1]) {
			out = append(out, s[start:pos+size])
			start = pos + size
		}
		pos += size
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func splitRunes(s string, n int) []string {
	if n < 1 {
		n = 1
	}
	r := []rune(s)
	var out []string
	for len(r) > n {
		out = append(out, string(r[:n]))
		r = r[n:]
	}
	return append(out, string(r))
}

// pack fills chunks with whole segments up to target tokens, starting each chunk with the tail of the previous
// one. A new page starts a new chunk so citations point at the right page.
func pack(segs []segment, target, overlap float64) []chunk {
	var out []chunk
	var cur []segment
	fresh := 0
	emit := func() {
		if fresh > 0 {
			var b strings.Builder
			for i, s := range cur {
				if i > 0 {
					b.WriteString(s.join)
				}
				b.WriteString(s.text)
			}
			out = append(out, chunk{Page: cur[0].page, Text: b.String()})
		}
		fresh = 0
	}
	var words, chars int
	for _, s := range segs {
		if len(cur) > 0 && s.page != cur[len(cur)-1].page {
			emit()
			cur, words, chars = nil, 0, 0
		}
		join := 0
		if len(cur) > 0 {
			join = utf8.RuneCountInString(s.join)
		}
		if len(cur) > 0 && tokenCount(words+s.words, chars+join+s.chars) > target {
			emit()
			cur = tail(cur, overlap)
			words, chars = measure(cur)
			join = 0
			if len(cur) > 0 {
				join = utf8.RuneCountInString(s.join)
				if tokenCount(words+s.words, chars+join+s.chars) > target {
					cur, words, chars, join = nil, 0, 0, 0
				}
			}
		}
		cur = append(cur, s)
		words += s.words
		chars += join + s.chars
		fresh++
	}
	emit()
	return out
}

// tail returns the trailing segments that fit in overlap tokens, or the last words of the last segment when it
// is too long by itself.
func tail(cur []segment, overlap float64) []segment {
	if overlap <= 0 || len(cur) == 0 {
		return nil
	}
	i := len(cur)
	for i > 0 && tokenCount(measure(cur[i-1:])) <= overlap {
		i--
	}
	if i < len(cur) {
		return append([]segment(nil), cur[i:]...)
	}
	last := cur[len(cur)-1]
	words := strings.Fields(last.text)
	k := len(words)
	for k > 0 && tokens(strings.Join(words[k-1:], " ")) <= overlap {
		k--
	}
	if k == len(words) {
		return nil
	}
	return []segment{newSegment(last.page, strings.Join(words[k:], " "), "\n\n")}
}
