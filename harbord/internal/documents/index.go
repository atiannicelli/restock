package documents

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

const tables = `
CREATE TABLE IF NOT EXISTS doc_chunks (
  id INTEGER PRIMARY KEY,
  document_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  page INTEGER,
  text TEXT NOT NULL,
  scope TEXT NOT NULL,
  session_id TEXT,
  model TEXT,
  embedding BLOB
);
CREATE INDEX IF NOT EXISTS doc_chunks_document ON doc_chunks(document_id, seq);
CREATE INDEX IF NOT EXISTS doc_chunks_session ON doc_chunks(session_id);
CREATE VIRTUAL TABLE IF NOT EXISTS doc_chunks_fts USING fts5(
  text, content='doc_chunks', content_rowid='id', tokenize='porter unicode61 remove_diacritics 2'
);
CREATE TRIGGER IF NOT EXISTS doc_chunks_ai AFTER INSERT ON doc_chunks BEGIN
  INSERT INTO doc_chunks_fts(rowid, text) VALUES (new.id, new.text);
END;
CREATE TRIGGER IF NOT EXISTS doc_chunks_ad AFTER DELETE ON doc_chunks BEGIN
  INSERT INTO doc_chunks_fts(doc_chunks_fts, rowid, text) VALUES ('delete', old.id, old.text);
END;
CREATE TRIGGER IF NOT EXISTS doc_chunks_au AFTER UPDATE OF text ON doc_chunks BEGIN
  INSERT INTO doc_chunks_fts(doc_chunks_fts, rowid, text) VALUES ('delete', old.id, old.text);
  INSERT INTO doc_chunks_fts(rowid, text) VALUES (new.id, new.text);
END;
`

func createTables(db *store.DB) error {
	if _, err := db.SQL().Exec(tables); err != nil {
		return fmt.Errorf("documents: create tables: %w", err)
	}
	return nil
}

const embedBatch = 16

// process extracts, chunks and embeds one document and marks it ready or failed.
func (s *Service) process(ctx context.Context, id string) {
	d, err := s.Get(ctx, id)
	if err != nil || d.State != StateProcessing {
		return
	}
	log := s.log.With("document", id)
	ex, err := s.extract(ctx, s.path(d), d.MediaType)
	if ctx.Err() != nil {
		return
	}
	var chunks []chunk
	if err == nil {
		chunks = chunkPages(ex.Pages, chunkTokens, overlapTokens)
		if len(chunks) == 0 {
			err = errNoText
		}
	}
	if err != nil {
		log.Warn("document processing failed", "err", err)
		s.finish(ctx, id, func(d *Document) {
			msg := err.Error()
			d.State, d.Error = StateFailed, &msg
		})
		return
	}
	model := s.config(ctx).EmbeddingModel
	var vecs [][]float32
	if model != "" && s.opts.Chatter != nil {
		texts := make([]string, len(chunks))
		for i, c := range chunks {
			texts[i] = c.Text
		}
		vecs, err = s.embed(ctx, model, docPrefix(model, d.Title), texts)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Warn("embedding failed; document is searchable by keyword only", "model", model, "err", err)
			vecs, model = nil, ""
		}
	} else {
		model = ""
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	cur, err := s.Get(ctx, id)
	if err != nil || cur.State != StateProcessing {
		return
	}
	if err := s.insertChunks(ctx, cur, chunks, model, vecs); err != nil {
		log.Error("store document chunks", "err", err)
		msg := "could not index the document: " + err.Error()
		cur.State, cur.Error = StateFailed, &msg
		_ = s.put(ctx, cur)
		return
	}
	cur.State, cur.Error, cur.Chunks, cur.EmbeddingModel = StateReady, nil, len(chunks), model
	if ex.NumPages > 0 {
		n := ex.NumPages
		cur.Pages = &n
	}
	if !cur.TitleSet && ex.Title != "" {
		cur.Title = truncateRunes(ex.Title, MaxTitle)
	}
	if err := s.put(ctx, cur); err != nil {
		log.Error("store document", "err", err)
		return
	}
	log.Info("document ready", "chunks", len(chunks), "embedded", model != "")
}

func (s *Service) finish(ctx context.Context, id string, fn func(*Document)) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	d, err := s.Get(ctx, id)
	if err != nil || d.State != StateProcessing {
		return
	}
	fn(d)
	if err := s.put(ctx, d); err != nil {
		s.log.Error("store document", "document", id, "err", err)
	}
}

func (s *Service) insertChunks(ctx context.Context, d *Document, chunks []chunk, model string, vecs [][]float32) error {
	tx, err := s.db.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM doc_chunks WHERE document_id = ?`, d.ID); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO doc_chunks(document_id, seq, page, text, scope, session_id, model, embedding)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, c := range chunks {
		var page, sess, mdl any
		var emb any
		if c.Page > 0 {
			page = c.Page
		}
		if d.SessionID != nil {
			sess = *d.SessionID
		}
		if vecs != nil {
			mdl, emb = model, encodeVector(vecs[i])
		}
		if _, err := stmt.ExecContext(ctx, d.ID, i, page, c.Text, d.Scope, sess, mdl, emb); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) embed(ctx context.Context, model, prefix string, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for i := 0; i < len(texts); i += embedBatch {
		batch := texts[i:min(i+embedBatch, len(texts))]
		in := make([]string, len(batch))
		for j, t := range batch {
			in[j] = prefix + truncateRunes(t, 8000)
		}
		vecs, err := s.opts.Chatter.Embed(ctx, model, in)
		if err != nil {
			return nil, err
		}
		if len(vecs) != len(batch) {
			return nil, fmt.Errorf("embedding returned %d vectors for %d inputs", len(vecs), len(batch))
		}
		for _, v := range vecs {
			out = append(out, normalize(v))
		}
	}
	return out, nil
}

// Backfill embeds the chunks of ready documents that have no embedding from the current embedding model, for
// example after an embedding model is stocked or changed. It returns how many chunks it embedded.
func (s *Service) Backfill(ctx context.Context) (int, error) {
	model := s.config(ctx).EmbeddingModel
	if model == "" || s.opts.Chatter == nil {
		return 0, nil
	}
	total := 0
	for ctx.Err() == nil {
		type row struct {
			id   int64
			doc  string
			text string
		}
		var rows []row
		r, err := s.db.SQL().QueryContext(ctx, `SELECT id, document_id, text FROM doc_chunks
			WHERE model IS NULL OR model != ? ORDER BY document_id, seq LIMIT ?`, model, embedBatch)
		if err != nil {
			return total, err
		}
		for r.Next() {
			var x row
			if err := r.Scan(&x.id, &x.doc, &x.text); err != nil {
				r.Close()
				return total, err
			}
			rows = append(rows, x)
		}
		r.Close()
		if err := r.Err(); err != nil {
			return total, err
		}
		if len(rows) == 0 {
			break
		}
		for i := range rows {
			if rows[i].doc != rows[0].doc {
				rows = rows[:i]
				break
			}
		}
		texts := make([]string, len(rows))
		for i := range rows {
			texts[i] = rows[i].text
		}
		title := ""
		if d, err := s.Get(ctx, rows[0].doc); err == nil {
			title = d.Title
		}
		vecs, err := s.embed(ctx, model, docPrefix(model, title), texts)
		if err != nil {
			return total, err
		}
		for i, x := range rows {
			if _, err := s.db.SQL().ExecContext(ctx, `UPDATE doc_chunks SET model = ?, embedding = ? WHERE id = ?`,
				model, encodeVector(vecs[i]), x.id); err != nil {
				return total, err
			}
		}
		total += len(rows)
		docs := map[string]bool{}
		for _, x := range rows {
			docs[x.doc] = true
		}
		s.writeMu.Lock()
		for id := range docs {
			if d, err := s.Get(ctx, id); err == nil && d.EmbeddingModel != model {
				var left int
				_ = s.db.SQL().QueryRowContext(ctx, `SELECT count(*) FROM doc_chunks WHERE document_id = ? AND (model IS NULL OR model != ?)`, id, model).Scan(&left)
				if left == 0 {
					d.EmbeddingModel = model
					_ = s.put(ctx, d)
				}
			}
		}
		s.writeMu.Unlock()
	}
	return total, ctx.Err()
}

// docPrefix and queryPrefix are the task prefixes the common embedding models were trained with.
func docPrefix(model, title string) string {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "nomic-embed"):
		return "search_document: "
	case strings.Contains(m, "embeddinggemma"):
		if title == "" {
			title = "none"
		}
		return "title: " + title + " | text: "
	}
	return ""
}

func queryPrefix(model string) string {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "nomic-embed"):
		return "search_query: "
	case strings.Contains(m, "embeddinggemma"):
		return "task: search result | query: "
	}
	return ""
}

func normalize(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	out := make([]float32, len(v))
	if sum == 0 {
		return out
	}
	n := math.Sqrt(sum)
	for i, x := range v {
		out[i] = float32(float64(x) / n)
	}
	return out
}

func encodeVector(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

// dot is the cosine similarity of a normalised query and an encoded normalised vector.
func dot(q []float32, b []byte) float64 {
	if len(b) != 4*len(q) {
		return math.Inf(-1)
	}
	var s float64
	for i, x := range q {
		s += float64(x) * float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:])))
	}
	return s
}

// Hit is one search result: a chunk of a document.
type Hit struct {
	DocumentID string
	Title      string
	Filename   string
	MediaType  string
	Scope      string
	SessionID  string
	// Page is the PDF page the chunk starts on, or 0.
	Page    int
	Text    string
	Snippet string
	// URL is the portal URL of the original file, with #page=N for PDFs.
	URL   string
	Score float64
}

type candidate struct {
	id      int64
	doc     string
	page    int
	text    string
	snippet string
}

const (
	rrfK      = 60
	sideLimit = 50
)

// Search finds the chunks most relevant to query among library documents and the session's documents (library
// only when sessionID is empty), ranking keyword and vector matches together by reciprocal rank fusion.
func (s *Service) Search(ctx context.Context, sessionID, query string, limit int) ([]Hit, error) {
	if limit <= 0 {
		limit = 5
	}
	terms := queryTerms(query)
	var kw []candidate
	if len(terms) > 0 {
		var err error
		kw, err = s.ftsSearch(ctx, sessionID, ftsQuery(terms), sideLimit)
		if err != nil {
			return nil, err
		}
	}
	var vec []candidate
	if model := s.config(ctx).EmbeddingModel; model != "" && s.opts.Chatter != nil && strings.TrimSpace(query) != "" {
		qv, err := s.opts.Chatter.Embed(ctx, model, []string{queryPrefix(model) + query})
		switch {
		case err != nil:
			s.log.Debug("query embedding failed; keyword search only", "err", err)
		case len(qv) == 1:
			vec, err = s.vectorSearch(ctx, sessionID, model, normalize(qv[0]), sideLimit)
			if err != nil {
				return nil, err
			}
		}
	}
	scores := map[int64]float64{}
	byID := map[int64]candidate{}
	for rank, c := range kw {
		scores[c.id] += 1 / float64(rrfK+rank+1)
		byID[c.id] = c
	}
	for rank, c := range vec {
		scores[c.id] += 1 / float64(rrfK+rank+1)
		if _, ok := byID[c.id]; !ok {
			c.snippet = snippetFor(c.text, terms)
			byID[c.id] = c
		}
	}
	order := make([]int64, 0, len(scores))
	for id := range scores {
		order = append(order, id)
	}
	sort.Slice(order, func(i, j int) bool {
		if scores[order[i]] != scores[order[j]] {
			return scores[order[i]] > scores[order[j]]
		}
		return order[i] < order[j]
	})
	docs := map[string]*Document{}
	var hits []Hit
	for _, id := range order {
		if len(hits) >= limit {
			break
		}
		c := byID[id]
		d, ok := docs[c.doc]
		if !ok {
			var err error
			if d, err = s.Get(ctx, c.doc); err != nil {
				d = nil
			}
			docs[c.doc] = d
		}
		if d == nil {
			continue
		}
		h := Hit{
			DocumentID: d.ID, Title: d.Title, Filename: d.Filename, MediaType: d.MediaType, Scope: d.Scope,
			Page: c.page, Text: c.text, Snippet: c.snippet, URL: d.PageURL(s.opts.URLPrefix, c.page), Score: scores[id],
		}
		if d.SessionID != nil {
			h.SessionID = *d.SessionID
		}
		hits = append(hits, h)
	}
	return hits, nil
}

func (s *Service) ftsSearch(ctx context.Context, sessionID, match string, limit int) ([]candidate, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT c.id, c.document_id, coalesce(c.page, 0), c.text,
			snippet(doc_chunks_fts, 0, '', '', '…', 32)
		FROM doc_chunks_fts JOIN doc_chunks c ON c.id = doc_chunks_fts.rowid
		WHERE doc_chunks_fts MATCH ? AND (c.scope = 'library' OR (? != '' AND c.session_id = ?))
		ORDER BY bm25(doc_chunks_fts) LIMIT ?`, match, sessionID, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.doc, &c.page, &c.text, &c.snippet); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) vectorSearch(ctx context.Context, sessionID, model string, q []float32, limit int) ([]candidate, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT id, document_id, coalesce(page, 0), text, embedding FROM doc_chunks
		WHERE model = ? AND embedding IS NOT NULL AND (scope = 'library' OR (? != '' AND session_id = ?))`,
		model, sessionID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type scored struct {
		c     candidate
		score float64
	}
	var all []scored
	for rows.Next() {
		var c candidate
		var emb []byte
		if err := rows.Scan(&c.id, &c.doc, &c.page, &c.text, &emb); err != nil {
			return nil, err
		}
		all = append(all, scored{c, dot(q, emb)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		return all[i].c.id < all[j].c.id
	})
	out := make([]candidate, 0, min(limit, len(all)))
	for _, x := range all[:min(limit, len(all))] {
		out = append(out, x.c)
	}
	return out, nil
}

var stopwords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true, "by": true, "do": true,
	"does": true, "for": true, "from": true, "how": true, "i": true, "in": true, "is": true, "it": true,
	"me": true, "my": true, "of": true, "on": true, "or": true, "should": true, "the": true, "this": true,
	"to": true, "what": true, "when": true, "where": true, "which": true, "who": true, "why": true, "with": true,
	"you": true, "your": true, "can": true, "about": true, "was": true, "were": true, "that": true,
}

// queryTerms splits a query into lowercased words, dropping stopwords unless nothing else is left.
func queryTerms(q string) []string {
	words := strings.FieldsFunc(strings.ToLower(q), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	var out, all []string
	seen := map[string]bool{}
	for _, w := range words {
		if seen[w] {
			continue
		}
		seen[w] = true
		all = append(all, w)
		if !stopwords[w] {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		out = all
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

// ftsQuery ORs the quoted terms so any of them matches; bm25 ranks chunks with more of them first.
func ftsQuery(terms []string) string {
	q := make([]string, len(terms))
	for i, t := range terms {
		q[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	return strings.Join(q, " OR ")
}

// snippetFor returns about 200 characters of text around the first query term it contains.
func snippetFor(text string, terms []string) string {
	const width = 200
	r := []rune(strings.Join(strings.Fields(text), " "))
	if len(r) <= width {
		return string(r)
	}
	lower := strings.ToLower(string(r))
	at := -1
	for _, t := range terms {
		if i := strings.Index(lower, t); i >= 0 && (at < 0 || i < at) {
			at = i
		}
	}
	start := 0
	if at > 0 {
		start = len([]rune(lower[:at])) - width/4
		if start < 0 {
			start = 0
		}
	}
	end := min(start+width, len(r))
	s := string(r[start:end])
	if start > 0 {
		s = "…" + s
	}
	if end < len(r) {
		s += "…"
	}
	return s
}

// DocumentHit is the portal unified search DocumentHit schema.
type DocumentHit struct {
	DocumentID string `json:"document_id"`
	Title      string `json:"title"`
	Page       *int   `json:"page"`
	Snippet    string `json:"snippet"`
	URL        string `json:"url"`
}

// KeywordSearch finds library documents for the portal's unified search, best match first with one hit per
// document. total is how many documents match.
func (s *Service) KeywordSearch(ctx context.Context, q string, limit int) ([]DocumentHit, int, error) {
	terms := queryTerms(q)
	if len(terms) == 0 {
		return []DocumentHit{}, 0, nil
	}
	match := ftsQuery(terms)
	var total int
	err := s.db.SQL().QueryRowContext(ctx, `SELECT count(DISTINCT c.document_id)
		FROM doc_chunks_fts JOIN doc_chunks c ON c.id = doc_chunks_fts.rowid
		WHERE doc_chunks_fts MATCH ? AND c.scope = 'library'`, match).Scan(&total)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, 0, err
	}
	cands, err := s.ftsSearch(ctx, "", match, max(limit*10, 100))
	if err != nil {
		return nil, 0, err
	}
	hits := []DocumentHit{}
	seen := map[string]bool{}
	for _, c := range cands {
		if len(hits) >= limit {
			break
		}
		if seen[c.doc] {
			continue
		}
		seen[c.doc] = true
		d, err := s.Get(ctx, c.doc)
		if err != nil {
			continue
		}
		h := DocumentHit{DocumentID: d.ID, Title: d.Title, Snippet: c.snippet, URL: d.PageURL(s.opts.URLPrefix, c.page)}
		if c.page > 0 {
			p := c.page
			h.Page = &p
		}
		hits = append(hits, h)
	}
	return hits, total, nil
}
