// Package memory provides a pure-Go Hybrid BM25 + Vector Cosine RAG store fused
// via Reciprocal Rank Fusion (k=60), pre-seeded at startup from runbooks/*.md,
// with human operator RCA correction feedback boosting replay retrieval accuracy.
package memory

import (
	"context"
	"fmt"
	"hash/fnv"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Hybrid RAG tuning constants matching docs/01-research-and-blockers.md §2.2 & §4.6.
const (
	DefaultRRFK          = 60.0
	DefaultVectorDims    = 256
	DefaultBM25K1        = 1.5
	DefaultBM25B         = 0.75
	DefaultFeedbackBoost = 2.5 // Verified human correction multiplier over baseline RRF score
)

// DocumentSource identifies the origin category of an indexed episodic memory document.
const (
	SourceRunbook         = "runbook"
	SourcePostmortem      = "postmortem"
	SourceHumanFeedback   = "human_feedback"
	SourceIncidentEpisode = "incident_episode"
)

// Verdict constants for RecordRCAFeedback.
const (
	VerdictAccurate = "accurate"
	VerdictWrong    = "wrong"
	VerdictPartial  = "partial"
)

// MemoryDocument is a unit of knowledge stored in Hybrid RAG episodic memory.
type MemoryDocument struct {
	ID                string            `json:"id"`
	Title             string            `json:"title"`
	Content           string            `json:"content"`
	Source            string            `json:"source"` // runbook | postmortem | human_feedback | incident_episode
	Service           string            `json:"service,omitempty"`
	ActualRootService string            `json:"actual_root_service,omitempty"`
	IncidentID        string            `json:"incident_id,omitempty"`
	Tags              []string          `json:"tags,omitempty"`
	Metadata          map[string]string `json:"metadata,omitempty"`
	Boost             float64           `json:"boost,omitempty"` // >= 1.0; verified human corrections receive elevated boost
	CreatedAt         time.Time         `json:"created_at"`
}

// MemoryHit is a ranked Hybrid RAG search result combining BM25 + vector cosine via RRF(k=60).
type MemoryHit struct {
	Document    MemoryDocument `json:"document"`
	RRFScore    float64        `json:"rrf_score"`
	BM25Score   float64        `json:"bm25_score"`
	CosineScore float64        `json:"cosine_score"`
	BM25Rank    int            `json:"bm25_rank"`
	VectorRank  int            `json:"vector_rank"`
	Excerpt     string         `json:"excerpt"`
}

// RCAFeedbackRecord captures an operator's accuracy verdict and correction on an incident.
type RCAFeedbackRecord struct {
	IncidentID        string    `json:"incident_id"`
	Verdict           string    `json:"verdict"` // accurate | wrong | partial
	ActualRootService string    `json:"actual_root_service"`
	CorrectionNote    string    `json:"correction_note"`
	OperatorID        string    `json:"operator_id,omitempty"`
	SymptomContext    string    `json:"symptom_context,omitempty"`
	RecordedAt        time.Time `json:"recorded_at"`
}

type indexedDoc struct {
	doc       MemoryDocument
	terms     map[string]int
	length    int
	embedding []float32
}

// Store is a concurrency-safe pure-Go Hybrid BM25 + Vector Cosine RRF(k=60) store.
type Store struct {
	mu           sync.RWMutex
	docs         map[string]*indexedDoc
	docFreq      map[string]int
	totalLen     int
	vectorDims   int
	rrfK         float64
	feedbacks    map[string][]RCAFeedbackRecord
	incidentText map[string]string // incidentID -> symptom/summary context for feedback replay
}

// NewStore constructs a new pure-Go Hybrid RAG memory store.
func NewStore() *Store {
	return &Store{
		docs:         make(map[string]*indexedDoc),
		docFreq:      make(map[string]int),
		vectorDims:   DefaultVectorDims,
		rrfK:         DefaultRRFK,
		feedbacks:    make(map[string][]RCAFeedbackRecord),
		incidentText: make(map[string]string),
	}
}

// SeedRunbooksDir indexes every *.md file (excluding README.md) from dir.
// Returns the number of runbooks indexed.
func (s *Store) SeedRunbooksDir(ctx context.Context, dir string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("memory: read runbooks dir %s: %w", dir, err)
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".md") || strings.EqualFold(name, "README.md") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		raw, readErr := os.ReadFile(fullPath)
		if readErr != nil {
			return count, fmt.Errorf("memory: read runbook %s: %w", fullPath, readErr)
		}
		if err := s.indexRunbookMarkdown(ctx, name, string(raw)); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// SeedRunbooksFS indexes every *.md file (excluding README.md) from an fs.FS.
func (s *Store) SeedRunbooksFS(ctx context.Context, fsys fs.FS) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return 0, fmt.Errorf("memory: read runbooks fs: %w", err)
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".md") || strings.EqualFold(name, "README.md") {
			continue
		}
		raw, readErr := fs.ReadFile(fsys, name)
		if readErr != nil {
			return count, fmt.Errorf("memory: read runbook %s: %w", name, readErr)
		}
		if err := s.indexRunbookMarkdown(ctx, name, string(raw)); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

func (s *Store) indexRunbookMarkdown(ctx context.Context, filename, content string) error {
	title := extractMarkdownTitle(content, filename)
	id := "runbook:" + strings.TrimSuffix(filename, filepath.Ext(filename))
	doc := MemoryDocument{
		ID:        id,
		Title:     title,
		Content:   content,
		Source:    SourceRunbook,
		Tags:      inferRunbookTags(filename, content),
		Metadata:  map[string]string{"file": filename},
		Boost:     1.0,
		CreatedAt: time.Now().UTC(),
	}
	return s.IndexDocument(ctx, doc, nil)
}

// IndexDocument inserts or updates doc in the BM25 inverted index and vector store.
// When embedding is nil or empty, a deterministic normalized embedding is computed
// from doc's title, service, tags, and content.
func (s *Store) IndexDocument(ctx context.Context, doc MemoryDocument, embedding []float32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	doc.ID = strings.TrimSpace(doc.ID)
	if doc.ID == "" {
		return fmt.Errorf("memory: document ID is required")
	}
	if doc.Boost <= 0 {
		doc.Boost = 1.0
	}
	if doc.CreatedAt.IsZero() {
		doc.CreatedAt = time.Now().UTC()
	}
	if doc.Source == "" {
		doc.Source = SourceIncidentEpisode
	}

	fullText := buildSearchableText(doc)
	tokens := tokenize(fullText)
	tf := make(map[string]int, len(tokens))
	for _, tok := range tokens {
		tf[tok]++
	}

	var vec []float32
	if len(embedding) > 0 {
		vec = normalizeVector(embedding)
	} else {
		vec = EmbedText(fullText, s.vectorDims)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Remove previous document term frequencies if overwriting an existing ID.
	if prev, exists := s.docs[doc.ID]; exists {
		s.totalLen -= prev.length
		for term := range prev.terms {
			s.docFreq[term]--
			if s.docFreq[term] <= 0 {
				delete(s.docFreq, term)
			}
		}
	}

	s.docs[doc.ID] = &indexedDoc{
		doc:       doc,
		terms:     tf,
		length:    len(tokens),
		embedding: vec,
	}
	s.totalLen += len(tokens)
	for term := range tf {
		s.docFreq[term]++
	}
	if doc.IncidentID != "" {
		s.incidentText[doc.IncidentID] = fullText
	}
	return nil
}

// RegisterIncidentContext remembers the symptom description of incidentID so
// subsequent RecordRCAFeedback calls automatically associate the human correction
// with the original symptoms for replay retrieval.
func (s *Store) RegisterIncidentContext(incidentID, symptomSummary string) {
	incidentID = strings.TrimSpace(incidentID)
	if incidentID == "" {
		return
	}
	s.mu.Lock()
	s.incidentText[incidentID] = strings.TrimSpace(symptomSummary)
	s.mu.Unlock()
}

// RecordRCAFeedback persists a human operator's RCA verdict & correction and
// indexes a high-priority episodic memory document (boosted in RRF) so future
// similar incidents surface the verified actual root cause first on replay.
func (s *Store) RecordRCAFeedback(ctx context.Context, incidentID, verdict, actualRootService, correctionNote string) error {
	return s.RecordRCAFeedbackWithOperator(ctx, incidentID, verdict, actualRootService, correctionNote, "", "")
}

// RecordRCAFeedbackWithOperator records operator RCA feedback along with optional
// operatorID and explicit symptom context.
func (s *Store) RecordRCAFeedbackWithOperator(ctx context.Context, incidentID, verdict, actualRootService, correctionNote, operatorID, symptomContext string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	incidentID = strings.TrimSpace(incidentID)
	if incidentID == "" {
		return fmt.Errorf("memory: incidentID is required")
	}
	verdict = strings.ToLower(strings.TrimSpace(verdict))
	if verdict == "" {
		verdict = VerdictAccurate
	}
	switch verdict {
	case VerdictAccurate, VerdictWrong, VerdictPartial:
	default:
		return fmt.Errorf("memory: invalid verdict %q (expected accurate|wrong|partial)", verdict)
	}

	s.mu.Lock()
	if strings.TrimSpace(symptomContext) == "" {
		symptomContext = s.incidentText[incidentID]
	}
	rec := RCAFeedbackRecord{
		IncidentID:        incidentID,
		Verdict:           verdict,
		ActualRootService: strings.TrimSpace(actualRootService),
		CorrectionNote:    strings.TrimSpace(correctionNote),
		OperatorID:        strings.TrimSpace(operatorID),
		SymptomContext:    strings.TrimSpace(symptomContext),
		RecordedAt:        time.Now().UTC(),
	}
	s.feedbacks[incidentID] = append(s.feedbacks[incidentID], rec)
	fbIndex := len(s.feedbacks[incidentID])
	s.mu.Unlock()

	// Verified corrections receive a stronger retrieval boost than baseline runbooks
	// so replayed incidents with matching symptoms rank the corrected root cause first.
	boost := DefaultFeedbackBoost
	if verdict == VerdictWrong && rec.ActualRootService != "" {
		boost = DefaultFeedbackBoost * 1.4
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Verified Human RCA Feedback for incident %s (verdict=%s).\n", incidentID, verdict)
	if rec.ActualRootService != "" {
		fmt.Fprintf(&b, "Verified actual root cause service: %s.\n", rec.ActualRootService)
	}
	if rec.CorrectionNote != "" {
		fmt.Fprintf(&b, "Operator correction: %s\n", rec.CorrectionNote)
	}
	if rec.SymptomContext != "" {
		fmt.Fprintf(&b, "Original incident symptoms: %s\n", rec.SymptomContext)
	}

	doc := MemoryDocument{
		ID:                fmt.Sprintf("feedback:%s:%d", incidentID, fbIndex),
		Title:             fmt.Sprintf("Verified RCA Feedback (%s): root=%s", verdict, rec.ActualRootService),
		Content:           b.String(),
		Source:            SourceHumanFeedback,
		Service:           rec.ActualRootService,
		ActualRootService: rec.ActualRootService,
		IncidentID:        incidentID,
		Tags:              []string{"human_feedback", verdict, rec.ActualRootService},
		Metadata: map[string]string{
			"verdict":             verdict,
			"actual_root_service": rec.ActualRootService,
			"operator_id":         rec.OperatorID,
		},
		Boost:     boost,
		CreatedAt: rec.RecordedAt,
	}
	return s.IndexDocument(ctx, doc, nil)
}

// FeedbackHistory returns all recorded human RCA feedback entries for incidentID.
func (s *Store) FeedbackHistory(incidentID string) []RCAFeedbackRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := s.feedbacks[strings.TrimSpace(incidentID)]
	out := make([]RCAFeedbackRecord, len(list))
	copy(out, list)
	return out
}

// Count returns the total number of documents currently indexed.
func (s *Store) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.docs)
}

// HybridSearch executes BM25 lexical scoring and dense vector cosine similarity
// and fuses both rankings via Reciprocal Rank Fusion (k=60), applying document
// feedback boost multipliers.
func (s *Store) HybridSearch(ctx context.Context, query string, queryEmbedding []float32, topK int) ([]MemoryHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if topK <= 0 {
		topK = 5
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	if len(s.docs) == 0 {
		return []MemoryHit{}, nil
	}

	queryTokens := tokenize(query)
	var qVec []float32
	if len(queryEmbedding) > 0 {
		qVec = normalizeVector(queryEmbedding)
	} else {
		qVec = EmbedText(query, s.vectorDims)
	}

	n := float64(len(s.docs))
	avgDocLen := float64(s.totalLen) / n
	if avgDocLen <= 0 {
		avgDocLen = 1
	}

	type scored struct {
		id     string
		doc    *indexedDoc
		bm25   float64
		cosine float64
	}
	items := make([]scored, 0, len(s.docs))
	for id, d := range s.docs {
		bm := computeBM25(queryTokens, d, s.docFreq, n, avgDocLen)
		cos := cosineSimilarity(qVec, d.embedding)
		items = append(items, scored{
			id:     id,
			doc:    d,
			bm25:   bm,
			cosine: cos,
		})
	}

	// Rank by BM25 descending (tie-break deterministically by ID).
	bm25Order := make([]scored, len(items))
	copy(bm25Order, items)
	sort.Slice(bm25Order, func(i, j int) bool {
		if bm25Order[i].bm25 != bm25Order[j].bm25 {
			return bm25Order[i].bm25 > bm25Order[j].bm25
		}
		return bm25Order[i].id < bm25Order[j].id
	})
	bm25Rank := make(map[string]int, len(bm25Order))
	for i, it := range bm25Order {
		bm25Rank[it.id] = i + 1
	}

	// Rank by cosine similarity descending (tie-break deterministically by ID).
	vecOrder := make([]scored, len(items))
	copy(vecOrder, items)
	sort.Slice(vecOrder, func(i, j int) bool {
		if vecOrder[i].cosine != vecOrder[j].cosine {
			return vecOrder[i].cosine > vecOrder[j].cosine
		}
		return vecOrder[i].id < vecOrder[j].id
	})
	vecRank := make(map[string]int, len(vecOrder))
	for i, it := range vecOrder {
		vecRank[it.id] = i + 1
	}

	hits := make([]MemoryHit, 0, len(items))
	for _, it := range items {
		// Skip completely irrelevant docs when query has terms and both signals are zero.
		if len(queryTokens) > 0 && it.bm25 <= 0 && it.cosine <= 0.05 {
			continue
		}
		br := bm25Rank[it.id]
		vr := vecRank[it.id]

		rrf := 0.0
		if it.bm25 > 0 {
			rrf += 1.0 / (s.rrfK + float64(br))
		}
		if it.cosine > 0 {
			rrf += 1.0 / (s.rrfK + float64(vr))
		}
		boost := it.doc.doc.Boost
		if boost <= 0 {
			boost = 1.0
		}
		rrf *= boost

		hits = append(hits, MemoryHit{
			Document:    it.doc.doc,
			RRFScore:    rrf,
			BM25Score:   it.bm25,
			CosineScore: it.cosine,
			BM25Rank:    br,
			VectorRank:  vr,
			Excerpt:     buildExcerpt(it.doc.doc.Content, 240),
		})
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].RRFScore != hits[j].RRFScore {
			return hits[i].RRFScore > hits[j].RRFScore
		}
		if hits[i].BM25Score != hits[j].BM25Score {
			return hits[i].BM25Score > hits[j].BM25Score
		}
		return hits[i].Document.ID < hits[j].Document.ID
	})

	if len(hits) > topK {
		hits = hits[:topK]
	}
	return hits, nil
}

func computeBM25(queryTokens []string, d *indexedDoc, docFreq map[string]int, numDocs, avgDocLen float64) float64 {
	if len(queryTokens) == 0 || d.length == 0 {
		return 0
	}
	seen := make(map[string]struct{}, len(queryTokens))
	score := 0.0
	for _, q := range queryTokens {
		if _, dup := seen[q]; dup {
			continue
		}
		seen[q] = struct{}{}
		tf := float64(d.terms[q])
		if tf == 0 {
			continue
		}
		df := float64(docFreq[q])
		idf := math.Log(1.0 + (numDocs-df+0.5)/(df+0.5))
		denom := tf + DefaultBM25K1*(1.0-DefaultBM25B+DefaultBM25B*(float64(d.length)/avgDocLen))
		score += idf * ((tf * (DefaultBM25K1 + 1.0)) / denom)
	}
	return score
}

// EmbedText computes a deterministic L2-normalized dense Float32 feature-hashing
// embedding over tokens and bigrams so offline Hybrid RAG vector cosine similarity
// works cleanly without external embedding API calls.
func EmbedText(text string, dims int) []float32 {
	if dims <= 0 {
		dims = DefaultVectorDims
	}
	vec := make([]float32, dims)
	tokens := tokenize(text)
	if len(tokens) == 0 {
		return vec
	}
	for i, tok := range tokens {
		addHashedFeature(vec, tok, 1.0)
		// Sub-word prefix/stem feature for partial matches (e.g. "goroutine" vs "goroutines").
		if len(tok) >= 5 {
			addHashedFeature(vec, tok[:5], 0.5)
		}
		// Bigram context feature.
		if i+1 < len(tokens) {
			addHashedFeature(vec, tok+"_"+tokens[i+1], 0.75)
		}
	}
	return normalizeVector(vec)
}

func addHashedFeature(vec []float32, feature string, weight float32) {
	h := fnv.New64a()
	_, _ = h.Write([]byte(feature))
	sum := h.Sum64()
	idx := int(sum % uint64(len(vec)))
	sign := float32(1.0)
	if (sum>>63)&1 == 1 {
		sign = -1.0
	}
	vec[idx] += sign * weight
}

func normalizeVector(in []float32) []float32 {
	out := make([]float32, len(in))
	var sumSq float64
	for _, v := range in {
		sumSq += float64(v) * float64(v)
	}
	if sumSq == 0 {
		return out
	}
	norm := float32(math.Sqrt(sumSq))
	for i, v := range in {
		out[i] = v / norm
	}
	return out
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	if dot < 0 {
		return 0
	}
	if dot > 1 {
		return 1
	}
	return dot
}

func buildSearchableText(doc MemoryDocument) string {
	var parts []string
	if doc.Title != "" {
		// Weight title slightly higher by repeating once.
		parts = append(parts, doc.Title, doc.Title)
	}
	if doc.Service != "" {
		parts = append(parts, doc.Service)
	}
	if doc.ActualRootService != "" {
		parts = append(parts, doc.ActualRootService, doc.ActualRootService)
	}
	if len(doc.Tags) > 0 {
		parts = append(parts, strings.Join(doc.Tags, " "))
	}
	if doc.Content != "" {
		parts = append(parts, doc.Content)
	}
	return strings.Join(parts, "\n")
}

func tokenize(s string) []string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tok := strings.ToLower(cur.String())
			if len(tok) > 1 {
				tokens = append(tokens, tok)
			}
			cur.Reset()
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	// Also split hyphen/underscore compound tokens (e.g., "python-ml-risk-svc" -> keeps both full token and parts).
	expanded := make([]string, 0, len(tokens)*2)
	for _, tok := range tokens {
		expanded = append(expanded, tok)
		if strings.ContainsAny(tok, "-_") {
			for _, sub := range strings.FieldsFunc(tok, func(r rune) bool { return r == '-' || r == '_' }) {
				if len(sub) > 1 {
					expanded = append(expanded, sub)
				}
			}
		}
	}
	return expanded
}

func extractMarkdownTitle(content, fallback string) string {
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
		}
	}
	return strings.TrimSuffix(fallback, filepath.Ext(fallback))
}

func inferRunbookTags(filename, content string) []string {
	lower := strings.ToLower(filename + " " + content)
	candidates := []string{"go", "node", "java", "python", "pprof", "v8_heap", "actuator_threaddump", "tracemalloc", "drift", "oom", "cascade", "crashloop", "a2a"}
	var tags []string
	for _, c := range candidates {
		if strings.Contains(lower, c) {
			tags = append(tags, c)
		}
	}
	return tags
}

func buildExcerpt(content string, maxChars int) string {
	cleaned := strings.Join(strings.Fields(content), " ")
	if len(cleaned) <= maxChars {
		return cleaned
	}
	return cleaned[:maxChars-3] + "..."
}
