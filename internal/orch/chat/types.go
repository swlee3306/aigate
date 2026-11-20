// Package chat is the server side of the dashboard chatbot (docs/62): the
// conversation loop, the eight read-only tools and the conversation storage
// rules.
//
// The prompt-injection guarantee is structural. This package reaches the
// outside world only through the narrow values handed to New (Deps):
//   - Store: conversation rows (chat tables only),
//   - Reader: read methods of tasks, events and approvals,
//   - Projects/Settings/GateSummary: read closures,
//   - Broker: one function that the caller binds to the two read-class
//     broker ops chat_turn and chat_status (a call of any other op is
//     refused here),
//   - Audit: the ledger event.
//
// It imports no package that can change a task, an approval, the registry, the
// policy or the configuration, never writes a file, never starts a process and
// never opens a network connection (structure_test.go pins the import list and
// the forbidden calls). A model that is talked into "doing something" can
// therefore only read and answer.
package chat

import (
	"context"
	"encoding/json"
	"time"

	"aigate/internal/orch/store"
)

// Limits of one question (docs/62).
const (
	MaxMessageRunes   = 4000
	MaxHops           = 8
	MaxToolCalls      = 12
	MaxToolOutputSize = 256 * 1024 // bytes, counted as JSON-escaped text
	TurnTimeout       = 90 * time.Second
	PerUserPerHour    = 30
	RetentionDays     = 30

	maxHistoryMessages = 12
	maxHistoryBytes    = 48 * 1024
	maxAnswerBytes     = 40 * 1024
	maxReadBytes       = 64 * 1024
	maxFileBytes       = 4 * 1024 * 1024 // a bigger file is not read at all
	maxSearchFileBytes = 512 * 1024
	maxSearchFiles     = 3000
	maxTreeEntries     = 200
	maxListItems       = 20
)

// Store is the chat storage; *store.Store satisfies it. Nothing else of the
// database is reachable from this package through it.
type Store interface {
	CreateChatConversation(ctx context.Context, c store.ChatConversation) error
	GetChatConversation(ctx context.Context, user, id string) (store.ChatConversation, error)
	ListChatConversations(ctx context.Context, user string, limit int) ([]store.ChatConversation, error)
	ListChatMessages(ctx context.Context, user, id string) ([]store.ChatMessage, error)
	AppendChatMessages(ctx context.Context, user, id string, msgs []store.ChatMessage) error
	DeleteChatConversation(ctx context.Context, user, id string) error
	PurgeChatBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

// Reader is the read-only view of orchestrator state the tools use.
type Reader interface {
	ListTasks(ctx context.Context, limit int) ([]store.Task, error)
	GetTask(ctx context.Context, id int64) (store.Task, error)
	Events(ctx context.Context, taskID int64) ([]store.Event, error)
	PendingApprovals(ctx context.Context) ([]store.Approval, error)
}

// Project is what the tools may know about a registered project. Dir is the
// project's clone folder, already verified by the caller to be a real
// directory under an allowed root; "" means not cloned (its files cannot be
// read). Per C2 the project's `AI 전송` switch is deliberately NOT consulted.
type Project struct {
	ID       string
	Provider string // "" when registered by path
	Remote   string // group/name on the provider, "" when none
	Dir      string
}

// BrokerError is a failed broker call, reduced to what this package needs.
type BrokerError struct {
	Code     string // the broker's code, or "broker_unavailable"
	Unsent   bool   // the request never completely left (nothing was spent)
	TimedOut bool
}

// Broker performs one broker op. The caller binds it to the broker client.
type Broker func(ctx context.Context, op string, args any) (json.RawMessage, *BrokerError)

// AuditEvent is the ledger record of one question (never the question or the
// answer).
type AuditEvent struct {
	User         string
	Conversation string
	Projects     []string
	Files        []string // "project:path" of every file read
	ToolCalls    int
	ToolErrors   int // calls that failed (not found, hidden, too large, ...)
	Hops         int
	Masked       int
	TokensIn     int64
	TokensOut    int64
	CostMicro    int64
	Result       string // "ok" or the error code
}

// Deps is everything the service needs from the outside.
type Deps struct {
	Store       Store
	Reader      Reader
	Projects    func(ctx context.Context) ([]Project, error)
	Settings    func(ctx context.Context) (any, error)
	GateSummary func(ctx context.Context, t store.Task) string // "" when none
	Broker      Broker
	Now         func() time.Time
	Audit       func(AuditEvent)
	NewID       func(prefix string) (string, error) // nil: random, prefix + 16 hex
	Timeout     time.Duration                       // whole-question limit; 0 = TurnTimeout (tests shorten it)
}

// TurnRequest is POST /chat/turn after strict decoding.
type TurnRequest struct {
	ConversationID string `json:"conversation_id"`
	ProjectID      string `json:"project_id"`
	TaskID         int64  `json:"task_id"`
	Message        string `json:"message"`
}

// ToolRecord is what the console shows for one tool call.
type ToolRecord struct {
	Name    string   `json:"name"`
	Summary string   `json:"summary"`
	Files   []string `json:"files,omitempty"`
}

// TurnResponse is the success body of POST /chat/turn.
type TurnResponse struct {
	ConversationID string       `json:"conversation_id"`
	MessageID      string       `json:"message_id"`
	Answer         string       `json:"answer"`
	Tools          []ToolRecord `json:"tools"`
	Usage          TurnUsage    `json:"usage"`
	Masked         int          `json:"masked"`
	Blocked        string       `json:"blocked"`
}

// TurnUsage is the token and hop count of a question.
type TurnUsage struct {
	Tokens int64 `json:"tokens"`
	Hops   int   `json:"hops"`
}

// Error is a refusal with the fixed code and sentence the API sends.
type Error struct {
	Status  int
	Code    string
	Message string
	// Tools is the record so far (sent with a timeout).
	Tools []ToolRecord
	// Free: nothing was spent, the per-user slot is given back.
	Free bool
}

func (e *Error) Error() string { return e.Code }

func fail(status int, code, msg string) *Error {
	return &Error{Status: status, Code: code, Message: msg}
}

// Status of the chat for GET /chat/status.
type Status struct {
	Enabled      bool `json:"enabled"`
	RemainingPct *int `json:"remaining_pct"`
	PerUserHour  int  `json:"per_user_hour"`
	// ConfigLocked: broker.json turns the chat off for good; the console
	// switch cannot enable it. ChangedAt: RFC3339 of the last console change.
	ConfigLocked bool   `json:"config_locked"`
	ChangedAt    string `json:"changed_at"`
}

// HTTP statuses of the refusals (plain numbers: this package has no net/http).
const (
	statusBadRequest    = 400
	statusForbidden     = 403
	statusNotFound      = 404
	statusTooLarge      = 413
	statusUnprocessable = 422
	statusTooMany       = 429
	statusInternal      = 500
	statusBadGateway    = 502
	statusUnavailable   = 503
	statusTimeout       = 504
)
