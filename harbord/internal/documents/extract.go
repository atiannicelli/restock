package documents

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	mediaPDF      = "application/pdf"
	mediaDOCX     = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	mediaRTF      = "application/rtf"
	mediaHTML     = "text/html"
	mediaMarkdown = "text/markdown"
	mediaText     = "text/plain"
	mediaCSV      = "text/csv"
)

var mediaByExt = map[string]string{
	".pdf":      mediaPDF,
	".docx":     mediaDOCX,
	".rtf":      mediaRTF,
	".html":     mediaHTML,
	".htm":      mediaHTML,
	".md":       mediaMarkdown,
	".markdown": mediaMarkdown,
	".txt":      mediaText,
	".text":     mediaText,
	".csv":      mediaCSV,
}

var extByMedia = map[string]string{
	mediaPDF: ".pdf", mediaDOCX: ".docx", mediaRTF: ".rtf", mediaHTML: ".html", mediaMarkdown: ".md",
	mediaText: ".txt", mediaCSV: ".csv", "text/rtf": ".rtf", "text/x-markdown": ".md",
}

// MediaTypes lists the media types uploads accept, for GET /ask.
func MediaTypes() []string {
	return []string{mediaPDF, mediaDOCX, mediaRTF, mediaHTML, mediaMarkdown, mediaText, mediaCSV}
}

// mediaTypeFor picks the media type of an upload from its file name, or from the part's Content-Type when the
// name has no known extension. It returns "" when the format isn't supported.
func mediaTypeFor(filename, partType string) string {
	if mt, ok := mediaByExt[strings.ToLower(filepath.Ext(filename))]; ok {
		return mt
	}
	pt := strings.ToLower(strings.TrimSpace(strings.Split(partType, ";")[0]))
	if ext, ok := extByMedia[pt]; ok {
		return mediaByExt[ext]
	}
	return ""
}

// sniff checks that the start of a file matches its claimed media type.
func sniff(mediaType string, head []byte) bool {
	switch mediaType {
	case mediaPDF:
		return bytes.Contains(head[:min(len(head), 1024)], []byte("%PDF-"))
	case mediaDOCX:
		return bytes.HasPrefix(head, []byte("PK\x03\x04"))
	case mediaRTF:
		return bytes.HasPrefix(bytes.TrimLeft(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")), " \t\r\n"), []byte(`{\rtf`))
	default:
		return !bytes.Contains(head, []byte{0})
	}
}

// pageText is the text of one page, or of the whole document when Page is 0.
type pageText struct {
	Page int
	Text string
}

type extracted struct {
	Pages []pageText
	// NumPages is set for paged formats (PDF).
	NumPages int
	Title    string
}

var errNoText = errors.New("no text could be extracted from this file")

const maxPDFPages = 20000

func (s *Service) extract(ctx context.Context, path, mediaType string) (extracted, error) {
	switch mediaType {
	case mediaPDF:
		return extractPDF(path)
	case mediaHTML:
		f, err := os.Open(path)
		if err != nil {
			return extracted{}, err
		}
		defer f.Close()
		title, text, err := extractHTML(f)
		if err != nil {
			return extracted{}, err
		}
		return extracted{Pages: []pageText{{Text: text}}, Title: title}, nil
	case mediaDOCX:
		text, err := s.textutil(ctx, path, "docx")
		if err != nil {
			s.log.Debug("textutil failed, reading docx directly", "err", err)
			text, err = extractDOCX(path)
		}
		if err != nil {
			return extracted{}, err
		}
		return extracted{Pages: []pageText{{Text: normalizeText(text)}}}, nil
	case mediaRTF:
		text, err := s.textutil(ctx, path, "rtf")
		if err != nil {
			return extracted{}, fmt.Errorf("RTF needs macOS textutil: %w", err)
		}
		return extracted{Pages: []pageText{{Text: normalizeText(text)}}}, nil
	default:
		b, err := os.ReadFile(path)
		if err != nil {
			return extracted{}, err
		}
		return extracted{Pages: []pageText{{Text: normalizeText(string(b))}}}, nil
	}
}

func (s *Service) textutil(ctx context.Context, path, format string) (string, error) {
	if _, err := os.Stat(s.opts.Textutil); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, s.opts.Textutil, "-convert", "txt", "-encoding", "UTF-8", "-stdout", "-format", format, path)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("textutil: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

var (
	reSpaces     = regexp.MustCompile(`[ \t\f\v\x{00a0}]+`)
	reBlankLines = regexp.MustCompile(`\n{3,}`)
)

// normalizeText makes text valid UTF-8 with \n line ends, trims trailing spaces and squeezes blank lines.
func normalizeText(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.TrimPrefix(s, "\uFEFF")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\x00", "")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRightFunc(l, unicode.IsSpace)
	}
	s = strings.Join(lines, "\n")
	s = reBlankLines.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func extractPDF(path string) (ex extracted, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("unreadable PDF: %v", r)
		}
	}()
	f, r, err := pdf.Open(path)
	if err != nil {
		return extracted{}, fmt.Errorf("unreadable PDF: %w", err)
	}
	defer f.Close()
	n := r.NumPage()
	ex.NumPages = n
	n = min(n, maxPDFPages)
	for i := 1; i <= n; i++ {
		p := r.Page(i)
		if p.V.IsNull() {
			continue
		}
		text, err := p.GetPlainText(nil)
		if err != nil {
			continue
		}
		if text = normalizeText(text); text != "" {
			ex.Pages = append(ex.Pages, pageText{Page: i, Text: text})
		}
	}
	if len(ex.Pages) == 0 {
		return ex, errors.New("this PDF has no text layer; scanned PDFs aren't supported")
	}
	if t := r.Trailer().Key("Info").Key("Title").Text(); strings.TrimSpace(t) != "" {
		ex.Title = strings.TrimSpace(t)
	}
	return ex, nil
}

var (
	htmlSkip = map[atom.Atom]bool{
		atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true, atom.Svg: true,
		atom.Iframe: true, atom.Object: true, atom.Head: true,
	}
	htmlBlock = map[atom.Atom]bool{
		atom.P: true, atom.Div: true, atom.Li: true, atom.Ul: true, atom.Ol: true, atom.H1: true, atom.H2: true,
		atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Tr: true, atom.Table: true,
		atom.Section: true, atom.Article: true, atom.Header: true, atom.Footer: true, atom.Blockquote: true,
		atom.Pre: true, atom.Hr: true, atom.Dl: true, atom.Dt: true, atom.Dd: true, atom.Figure: true,
		atom.Figcaption: true, atom.Main: true, atom.Nav: true, atom.Aside: true, atom.Address: true,
		atom.Caption: true, atom.Details: true, atom.Summary: true,
	}
)

// extractHTML returns the <title> and the visible text of an HTML document, with blank lines between blocks.
func extractHTML(r io.Reader) (title, text string, err error) {
	doc, err := html.Parse(r)
	if err != nil {
		return "", "", err
	}
	var b strings.Builder
	var walk func(n *html.Node, pre bool)
	walk = func(n *html.Node, pre bool) {
		switch n.Type {
		case html.TextNode:
			if pre {
				b.WriteString(n.Data)
			} else {
				b.WriteString(reSpaces.ReplaceAllString(strings.ReplaceAll(n.Data, "\n", " "), " "))
			}
			return
		case html.ElementNode:
			if n.DataAtom == atom.Title && title == "" && n.FirstChild != nil {
				title = strings.Join(strings.Fields(n.FirstChild.Data), " ")
			}
			if htmlSkip[n.DataAtom] {
				return
			}
			switch {
			case n.DataAtom == atom.Br:
				b.WriteString("\n")
				return
			case n.DataAtom == atom.Td || n.DataAtom == atom.Th:
				b.WriteString("\t")
			case htmlBlock[n.DataAtom]:
				b.WriteString("\n\n")
			}
			if n.DataAtom == atom.Pre {
				pre = true
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, pre)
		}
		if n.Type == html.ElementNode && htmlBlock[n.DataAtom] {
			b.WriteString("\n\n")
		}
	}
	walk(doc, false)
	if title == "" {
		if t := findTitle(doc); t != "" {
			title = t
		}
	}
	lines := strings.Split(b.String(), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	return title, normalizeText(strings.Join(lines, "\n")), nil
}

func findTitle(n *html.Node) string {
	if n.Type == html.ElementNode && n.DataAtom == atom.Title && n.FirstChild != nil {
		return strings.Join(strings.Fields(n.FirstChild.Data), " ")
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if t := findTitle(c); t != "" {
			return t
		}
	}
	return ""
}

// extractDOCX reads the paragraphs of word/document.xml.
func extractDOCX(path string) (string, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return "", fmt.Errorf("unreadable docx: %w", err)
	}
	defer z.Close()
	for _, f := range z.File {
		if f.Name != "word/document.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		return docxText(io.LimitReader(rc, 512<<20))
	}
	return "", errors.New("unreadable docx: no word/document.xml")
}

func docxText(r io.Reader) (string, error) {
	dec := xml.NewDecoder(r)
	var b strings.Builder
	inText := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("unreadable docx: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText = true
			case "tab":
				b.WriteString("\t")
			case "br", "cr":
				b.WriteString("\n")
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				b.WriteString("\n\n")
			}
		case xml.CharData:
			if inText {
				b.Write(t)
			}
		}
	}
	return b.String(), nil
}

// cleanFilename keeps the base name of an upload, without control characters, at most 255 bytes.
func cleanFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '/' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "." || name == ".." {
		name = ""
	}
	for len(name) > 255 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}

func titleFromFilename(name string) string {
	t := strings.TrimSpace(strings.TrimSuffix(name, filepath.Ext(name)))
	t = strings.Join(strings.Fields(strings.NewReplacer("_", " ").Replace(t)), " ")
	if t == "" {
		return "Untitled document"
	}
	return truncateRunes(t, MaxTitle)
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}
