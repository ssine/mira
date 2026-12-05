package views

import (
	"context"
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// Suggestions tell the Web console which earlier root conversations a draft of
// a new conversation resembles, so it can offer their working directories and
// the conversations themselves. Matching is lexical and runs in memory over a
// derived, disposable copy of titles and each root's first and last user
// message. Nothing here is authoritative and no model is involved.
const (
	suggestCorpusTTL   = 30 * time.Second
	suggestMaxRoots    = 2000
	suggestTextRunes   = 400
	suggestQueryRunes  = 2000
	suggestQueryTokens = 400
	suggestResults     = 12
)

type suggestDocument struct {
	engine, id, title, nodeID, cwd string
	updated                        time.Time
	titleTokens, bodyTokens        []uint64
}

type suggestCorpus struct {
	at        time.Time
	documents []suggestDocument
	frequency map[uint64]int
}

type suggestCache struct {
	mu      sync.Mutex
	corpora map[string]*suggestCorpus
}

type SuggestedConversation struct {
	Engine    string  `json:"engine"`
	ThreadID  string  `json:"threadId"`
	Title     string  `json:"title"`
	NodeID    string  `json:"nodeId"`
	Cwd       string  `json:"cwd"`
	UpdatedAt *string `json:"updatedAt"`
	Score     float64 `json:"score"`
}

func suggestHash(token string) uint64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(token))
	return hash.Sum64()
}

// suggestTokens returns the sorted, distinct hashes of a text's lowercase
// ASCII words (two or more characters) and of every pair of adjacent Han
// characters, which stands in for word segmentation.
func suggestTokens(text string, limit int) []uint64 {
	seen := map[uint64]struct{}{}
	add := func(token string) {
		if limit <= 0 || len(seen) < limit {
			seen[suggestHash(token)] = struct{}{}
		}
	}
	word := func(r rune) bool { return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' }
	runes := []rune(strings.ToLower(text))
	for index := 0; index < len(runes); {
		switch r := runes[index]; {
		case word(r):
			end := index + 1
			for end < len(runes) && (word(runes[end]) || runes[end] == '.' || runes[end] == '_' || runes[end] == '-') {
				end++
			}
			token := strings.TrimRight(string(runes[index:end]), "._-")
			if len(token) >= 2 {
				add(token)
			}
			index = end
		case unicode.Is(unicode.Han, r):
			end := index + 1
			for end < len(runes) && unicode.Is(unicode.Han, runes[end]) {
				end++
			}
			for start := index; start+1 < end; start++ {
				add(string(runes[start : start+2]))
			}
			index = end
		default:
			index++
		}
	}
	tokens := make([]uint64, 0, len(seen))
	for token := range seen {
		tokens = append(tokens, token)
	}
	sort.Slice(tokens, func(i, j int) bool { return tokens[i] < tokens[j] })
	return tokens
}

func suggestHas(tokens []uint64, token uint64) bool {
	index := sort.Search(len(tokens), func(i int) bool { return tokens[i] >= token })
	return index < len(tokens) && tokens[index] == token
}

func newSuggestCorpus(documents []suggestDocument, at time.Time) *suggestCorpus {
	corpus := &suggestCorpus{at: at, documents: documents, frequency: map[uint64]int{}}
	for _, document := range documents {
		previous, first := uint64(0), true
		merged := append(append(make([]uint64, 0, len(document.titleTokens)+len(document.bodyTokens)), document.titleTokens...), document.bodyTokens...)
		sort.Slice(merged, func(i, j int) bool { return merged[i] < merged[j] })
		for _, token := range merged {
			if first || token != previous {
				corpus.frequency[token]++
			}
			previous, first = token, false
		}
	}
	return corpus
}

// rank scores every document against the draft. A title match counts twice a
// body match, rarer terms weigh more, and a document must share at least two
// known terms (one when the draft has only one) to be offered at all.
func (corpus *suggestCorpus) rank(query string) []SuggestedConversation {
	if runes := []rune(query); len(runes) > suggestQueryRunes {
		query = string(runes[:suggestQueryRunes])
	}
	terms := []uint64{}
	for _, token := range suggestTokens(query, suggestQueryTokens) {
		if corpus.frequency[token] > 0 {
			terms = append(terms, token)
		}
	}
	results := []SuggestedConversation{}
	if len(terms) == 0 {
		return results
	}
	type scored struct {
		document *suggestDocument
		score    float64
	}
	need := min(2, len(terms))
	hits := []scored{}
	for index := range corpus.documents {
		document := &corpus.documents[index]
		score, matched := 0.0, 0
		for _, term := range terms {
			weight := 0.0
			if suggestHas(document.titleTokens, term) {
				weight += 2
			}
			if suggestHas(document.bodyTokens, term) {
				weight++
			}
			if weight == 0 {
				continue
			}
			matched++
			score += weight * math.Log(1+float64(len(corpus.documents))/float64(corpus.frequency[term]))
		}
		if matched >= need {
			hits = append(hits, scored{document, score})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		if !hits[i].document.updated.Equal(hits[j].document.updated) {
			return hits[i].document.updated.After(hits[j].document.updated)
		}
		return hits[i].document.id > hits[j].document.id
	})
	if len(hits) > suggestResults {
		hits = hits[:suggestResults]
	}
	for _, hit := range hits {
		var updated *string
		if !hit.document.updated.IsZero() {
			updated = optionalTime(&hit.document.updated)
		}
		results = append(results, SuggestedConversation{Engine: hit.document.engine, ThreadID: hit.document.id, Title: hit.document.title,
			NodeID: hit.document.nodeID, Cwd: hit.document.cwd, UpdatedAt: updated, Score: math.Round(hit.score*1000) / 1000})
	}
	return results
}

func suggestDocumentFrom(engine, id, title, nodeID, cwd string, updated time.Time, first, last string) suggestDocument {
	return suggestDocument{engine: engine, id: id, title: title, nodeID: nodeID, cwd: cwd, updated: updated,
		titleTokens: suggestTokens(title, 0), bodyTokens: suggestTokens(first+"\n"+last, 0)}
}

// loadSuggestCorpus reads the newest unarchived root conversations of both
// engines. Message text comes from the conversation index only, so a root that
// is not indexed yet is still matched by its title.
//
// The prefix is taken from the body concatenated with an empty string, not
// from the column itself: PostgreSQL 18.2 fails with "invalid byte sequence"
// when left() slices a stored (TOASTed) multibyte value mid-character, and
// the concatenation hands it a whole value instead.
func (service *Service) loadSuggestCorpus(ctx context.Context, storeID string) (*suggestCorpus, error) {
	directory, err := service.threadDirectory(ctx, storeID, false)
	if err != nil {
		return nil, err
	}
	roots := directory.roots
	if len(roots) > suggestMaxRoots {
		roots = roots[:suggestMaxRoots]
	}
	byID := make(map[string]*directoryThread, len(roots))
	ids := make([]string, 0, len(roots))
	for _, root := range roots {
		byID[root.id] = root
		ids = append(ids, root.id)
	}
	documents := make([]suggestDocument, 0, len(roots))
	err = pgx.BeginTxFunc(ctx, service.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '15s'`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT p.thread_id,COALESCE(NULLIF(n.value#>>'{}',''),p.title,''),
  COALESCE((SELECT left(m.body||'',$3) FROM mira_conversation_messages m WHERE m.engine='codex' AND m.store_id=p.store_id AND m.thread_id=p.thread_id
    AND m.generation=p.active_generation AND m.role='user' ORDER BY m.item_seq LIMIT 1),''),
  COALESCE((SELECT left(m.body||'',$3) FROM mira_conversation_messages m WHERE m.engine='codex' AND m.store_id=p.store_id AND m.thread_id=p.thread_id
    AND m.generation=p.active_generation AND m.role='user' ORDER BY m.item_seq DESC LIMIT 1),'')
 FROM codex_thread_projections p
 LEFT JOIN codex_store_state_entries n ON n.store_id=p.store_id AND n.field='names' AND NOT n.is_root AND n.entry_key=p.thread_id
 WHERE p.store_id=$1 AND p.thread_id=ANY($2::text[])`, storeID, ids, suggestTextRunes)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, title, first, last string
			if err := rows.Scan(&id, &title, &first, &last); err != nil {
				rows.Close()
				return err
			}
			if root := byID[id]; root != nil {
				documents = append(documents, suggestDocumentFrom("codex", id, title, root.nodeID, root.cwd, root.updated, first, last))
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT s.engine,s.session_id::text,s.title,s.node_id::text,s.cwd,s.updated_at,
  COALESCE((SELECT left(m.body||'',$1) FROM mira_conversation_messages m WHERE m.engine=s.engine AND m.store_id='' AND m.thread_id=s.session_id::text
    AND m.role='user' ORDER BY m.generation,m.item_seq LIMIT 1),''),
  COALESCE((SELECT left(m.body||'',$1) FROM mira_conversation_messages m WHERE m.engine=s.engine AND m.store_id='' AND m.thread_id=s.session_id::text
    AND m.role='user' ORDER BY m.generation DESC,m.item_seq DESC LIMIT 1),'')
 FROM (SELECT 'claude' AS engine,session_id,title,node_id,cwd,updated_at FROM mira_claude_sessions WHERE NOT archived
 UNION ALL SELECT 'antigravity',id,title,node_id,cwd,updated_at FROM mira_agy_sessions WHERE NOT archived) s ORDER BY s.updated_at DESC,s.session_id DESC LIMIT $2`, suggestTextRunes, suggestMaxRoots)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var engine, id, title, nodeID, cwd, first, last string
			var updated time.Time
			if err := rows.Scan(&engine, &id, &title, &nodeID, &cwd, &updated, &first, &last); err != nil {
				return err
			}
			documents = append(documents, suggestDocumentFrom(engine, id, title, nodeID, cwd, updated, first, last))
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(documents, func(i, j int) bool { return documents[i].updated.After(documents[j].updated) })
	if len(documents) > suggestMaxRoots {
		documents = documents[:suggestMaxRoots]
	}
	return newSuggestCorpus(documents, service.now()), nil
}

// SuggestConversations returns the root conversations most similar to a draft.
// The corpus is rebuilt at most every 30 seconds per store, one build at a time.
func (service *Service) SuggestConversations(ctx context.Context, storeID, query string) (Result, error) {
	if !safeStorePattern.MatchString(storeID) {
		return Result{}, pageError(400, "invalid_request", "无效的存储")
	}
	empty := Result{Status: 200, Body: map[string]any{"results": []SuggestedConversation{}}}
	if strings.TrimSpace(query) == "" {
		return empty, nil
	}
	service.suggest.mu.Lock()
	corpus := service.suggest.corpora[storeID]
	if corpus == nil || service.now().Sub(corpus.at) >= suggestCorpusTTL {
		// A draft changes while it is typed and its requests are aborted; let an
		// abandoned request still finish warming the corpus for the next one.
		buildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		fresh, err := service.loadSuggestCorpus(buildCtx, storeID)
		cancel()
		if err != nil {
			service.suggest.mu.Unlock()
			return Result{}, err
		}
		if service.suggest.corpora == nil || len(service.suggest.corpora) >= 4 {
			service.suggest.corpora = map[string]*suggestCorpus{}
		}
		service.suggest.corpora[storeID] = fresh
		corpus = fresh
	}
	service.suggest.mu.Unlock()
	return Result{Status: 200, Body: map[string]any{"results": corpus.rank(query), "conversations": len(corpus.documents)}}, nil
}
