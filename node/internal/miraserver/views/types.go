// Package views builds read-only Web projections from Mira's canonical
// PostgreSQL ThreadStore.
package views

import (
	"container/list"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const DefaultStoreID = "personal"

type Service struct {
	pool *pgxpool.Pool
	now  func() time.Time

	costMu        sync.Mutex
	costCache     map[string]*list.Element
	costLRU       list.List
	costReadSlots chan struct{}

	historyMu    sync.Mutex
	historyCache map[historyKey]*list.Element
	historyLRU   list.List

	directoryMu sync.Mutex
	directories map[string]*cachedThreadDirectory
	pageMu      sync.Mutex
	pageCache   map[string]*list.Element
	pageLRU     list.List
	pageBytes   int

	indexerWake     chan struct{}
	indexerProgress map[string]int64

	suggest suggestCache
}

func New(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, now: time.Now, costCache: map[string]*list.Element{}, costReadSlots: make(chan struct{}, 2), historyCache: map[historyKey]*list.Element{}}
}

type Result struct {
	Status int
	Body   map[string]any
}

type Thread struct {
	ThreadID           string         `json:"threadId"`
	ParentThreadID     *string        `json:"parentThreadId"`
	SourceKind         *string        `json:"sourceKind"`
	Title              *string        `json:"title"`
	Name               *string        `json:"name"`
	Archived           bool           `json:"archived"`
	Cwd                *string        `json:"cwd"`
	ForkedFromID       *string        `json:"forkedFromId"`
	ItemCount          int64          `json:"itemCount"`
	Generation         int64          `json:"generation"`
	TokenUsage         map[string]any `json:"tokenUsage"`
	TokenUsageSummary  map[string]any `json:"tokenUsageSummary,omitempty"`
	HasSubagents       bool           `json:"hasSubagents"`
	ListRoot           bool           `json:"listRoot"`
	SubagentCount      *int           `json:"subagentCount,omitempty"`
	ChildCount         *int           `json:"childCount,omitempty"`
	Model              *string        `json:"model"`
	ReasoningEffort    *string        `json:"reasoningEffort"`
	ServiceTier        *string        `json:"serviceTier"`
	CreatedAt          *string        `json:"createdAt"`
	UpdatedAt          *string        `json:"updatedAt"`
	ImportID           *string        `json:"importId"`
	ImportedItemCount  *int64         `json:"importedItemCount"`
	SourceNodeID       *string        `json:"sourceNodeId"`
	SourceCodexVersion *string        `json:"sourceCodexVersion"`
	ImportedAt         *string        `json:"importedAt"`
	RuntimeNodeID      *string        `json:"runtimeNodeId"`
	NodeAccountID      *string        `json:"nodeAccountId"`
	RuntimeBoundAt     *string        `json:"runtimeBoundAt"`
	Activity           map[string]any `json:"activity"`
	ReadState          map[string]any `json:"readState"`
	CostEstimate       map[string]any `json:"costEstimate,omitempty"`
}

type ThreadStatistics struct {
	CostEstimate      map[string]any
	TokenUsageSummary map[string]any
}

type TranscriptOptions struct {
	Cursor      *string
	Limit       int
	Tail        bool
	ToolDetails *bool
	Timings     map[string]time.Duration
	// From, with Cursor, reads tool details for one outline range [From, end).
	From *int64
}

type ProjectionOptions struct {
	ItemOffset                    int64
	InitialCwd                    string
	InitialTurnID                 string
	InitialTurnStartedAt          string
	InitialTurnStartedApproximate bool
	Fragments                     bool
	RecordedAt                    map[int64]string
	TimingRecords                 []map[string]any
	// Sequences, when set, gives each record's canonical item_seq. Index
	// outlines omit records that never render, so their sequences are sparse.
	Sequences []int64
}
