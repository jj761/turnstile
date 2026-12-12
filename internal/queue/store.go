// Package queue defines the shared waiting-room Store interface, in-memory fake, and Redis/Lua implementation.
package queue

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrAssigning indicates pre-queue Fisher-Yates assignment is currently running.
	ErrAssigning = errors.New("prequeue assignment in progress")
	// ErrNotLeader indicates a fenced write was rejected because the caller's lease is stale.
	ErrNotLeader = errors.New("not leader or stale lease")
	// ErrUnavailable indicates the backing store could not be reached.
	ErrUnavailable = errors.New("queue store unavailable")
)

// Lease represents an epoch-fenced leadership token.
type Lease struct {
	Node  string
	Epoch int64
}

// String formats the lease as "node|epoch" stored in Redis.
func (l Lease) String() string {
	return fmt.Sprintf("%s|%d", l.Node, l.Epoch)
}

// State is the shared cluster room state read by all nodes every 250 ms.
type State struct {
	Seq           int64
	ServedUpto    int64
	RoomActive    bool
	Mode          string
	AdmitRate     float64
	TicketsPerSec float64
	RedeemRatio   float64
	JoinRate      float64
	PrequeuePhase string // none | open | assigning | done
	Epoch         int64
	UpdatedMs     int64
	Paused        bool
	RateMin       float64
	RateMax       float64
	Redeems       int64
}

// ControlFields are the estimates and control flags written atomically by the leader.
type ControlFields struct {
	RoomActive    bool
	AdmitRate     float64
	TicketsPerSec float64
	RedeemRatio   float64
	JoinRate      float64
}

// NodeStats holds the last-second stats published by each Turnstile node.
type NodeStats struct {
	NodeID      string
	Requests    int64
	Sheds       int64
	Drops       int64
	InflightAvg float64
	Limit       int
	P95Ms       float64
	NewPasses   int64
	Joins       int64
	UpdatedMs   int64
}

// Checkpoint records (unix_ms, served_upto) pairs for rate and redeem-ratio estimation.
type Checkpoint struct {
	TimeMs     int64
	ServedUpto int64
}

// Store abstracts all shared queue, leadership, and rate-limiting operations.
type Store interface {
	Join(ctx context.Context, didHash string) (seq int64, err error)
	Redeem(ctx context.Context, seq int64, sid string) (ok bool, err error)
	LookupDevice(ctx context.Context, didHash string) (seq int64, found bool, err error)
	ReadState(ctx context.Context) (State, error)
	SetMode(ctx context.Context, mode string) error
	SetPaused(ctx context.Context, paused bool) error
	SetRateBounds(ctx context.Context, minRate, maxRate float64) error
	WriteControl(ctx context.Context, lease Lease, fields ControlFields) error
	Advance(ctx context.Context, lease Lease, n int64) (servedUpto int64, err error)
	AcquireLeader(ctx context.Context, node string) (Lease, bool, error)
	RenewLeader(ctx context.Context, lease Lease) (bool, error)
	ReleaseLeader(ctx context.Context, lease Lease) error
	PublishNodeStats(ctx context.Context, node string, s NodeStats) error
	ReadNodeStats(ctx context.Context, maxAge time.Duration) ([]NodeStats, error)
	ReadCheckpoints(ctx context.Context) ([]Checkpoint, error)
	AddActive(ctx context.Context, sids []string) error
	ActiveCount(ctx context.Context) (int64, error)
	UsePoWNonce(ctx context.Context, r string) (fresh bool, err error)
	AllowJoin(ctx context.Context, ipKey string, perMin, burst int) (ok bool, retryAfter time.Duration, err error)
	PrequeuePhase(ctx context.Context) (string, error)
	SetPrequeuePhase(ctx context.Context, lease Lease, phase string) error
	PrequeueMembers(ctx context.Context) ([]string, error)
	AssignPrequeue(ctx context.Context, lease Lease, ordered []string) error
	Reset(ctx context.Context) error
}
