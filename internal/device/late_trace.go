package device

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/internal/fstrack"
	"github.com/USA-RedDragon/talaria/protocol"
)

const (
	lateTraceFile  = "late-traces.json"
	lateTraceBytes = 8 << 20
	lateTraceLimit = 1024
	lateTraceTTL   = 7 * 24 * time.Hour
	lateWatchWait  = 24 * time.Hour
	lateWatchPoll  = 2 * time.Second
	lateSendRetry  = 10 * time.Second
)

type lateTraceKey struct {
	Device string `json:"device"`
	ID     string `json:"id"`
}

type lateTraceItem struct {
	lateTraceKey
	Queued time.Time           `json:"queued"`
	Watch  *executor.LateWatch `json:"watch,omitempty"`
	Trace  *protocol.Trace     `json:"trace,omitempty"`
}

type lateTraceSpool struct {
	path        string
	collectWake chan struct{}
	deliverWake chan struct{}
	mu          sync.Mutex
	items       []lateTraceItem
}

func openLateTraceSpool(dir string) (*lateTraceSpool, error) {
	q := &lateTraceSpool{path: filepath.Join(dir, lateTraceFile), collectWake: make(chan struct{}, 1), deliverWake: make(chan struct{}, 1)}
	f, err := os.Open(q.path)
	if errors.Is(err, os.ErrNotExist) {
		return q, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, lateTraceBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > lateTraceBytes {
		return nil, errors.New("late trace spool exceeds its size limit")
	}
	if err := json.Unmarshal(data, &q.items); err != nil {
		return nil, err
	}
	if len(q.items) > lateTraceLimit {
		return nil, errors.New("late trace spool exceeds its entry limit")
	}
	return q, nil
}

func notifyLate(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (q *lateTraceSpool) hasReports() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items) != 0
}

func (q *lateTraceSpool) snapshot() []lateTraceItem {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.items)
}

func (q *lateTraceSpool) add(key lateTraceKey, watch *executor.LateWatch) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.find(key) >= 0 {
		return nil
	}
	now := time.Now()
	items := slices.DeleteFunc(slices.Clone(q.items), func(i lateTraceItem) bool { return now.Sub(i.Queued) >= lateTraceTTL })
	items = append(items, lateTraceItem{lateTraceKey: key, Queued: now, Watch: watch})
	if err := q.save(items); err != nil {
		return err
	}
	notifyLate(q.collectWake)
	return nil
}

func (q *lateTraceSpool) finish(key lateTraceKey, trace *protocol.Trace) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.find(key)
	if i < 0 || q.items[i].Watch == nil {
		return nil
	}
	items := slices.Clone(q.items)
	item := items[i]
	item.Watch, item.Trace = nil, trace
	items = append(slices.Delete(items, i, i+1), item)
	if err := q.save(items); err != nil {
		return err
	}
	notifyLate(q.deliverWake)
	return nil
}

func (q *lateTraceSpool) prune(now time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := slices.DeleteFunc(slices.Clone(q.items), func(i lateTraceItem) bool { return now.Sub(i.Queued) >= lateTraceTTL })
	if len(items) == len(q.items) {
		return nil
	}
	return q.save(items)
}

func (q *lateTraceSpool) ack(key lateTraceKey) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.find(key)
	if i < 0 || q.items[i].Trace == nil {
		return nil
	}
	return q.save(slices.Delete(slices.Clone(q.items), i, i+1))
}

func (q *lateTraceSpool) find(key lateTraceKey) int {
	return slices.IndexFunc(q.items, func(i lateTraceItem) bool { return i.lateTraceKey == key })
}

func (q *lateTraceSpool) save(items []lateTraceItem) error {
	encoded := make([][]byte, 0, min(lateTraceLimit, len(items)))
	size := 2
	for _, item := range slices.Backward(items) {
		if len(encoded) == lateTraceLimit {
			break
		}
		b, err := json.Marshal(item)
		if err != nil {
			return err
		}
		cost := len(b)
		if len(encoded) > 0 {
			cost++
		}
		if size+cost > lateTraceBytes {
			if len(encoded) == 0 {
				return errors.New("report exceeds the late trace spool size limit")
			}
			break
		}
		encoded = append(encoded, b)
		size += cost
	}
	data := append(make([]byte, 0, size), '[')
	for i, b := range slices.Backward(encoded) {
		if i < len(encoded)-1 {
			data = append(data, ',')
		}
		data = append(data, b...)
	}
	data = append(data, ']')
	if err := writeLateTraceSpool(q.path, data); err != nil {
		return err
	}
	dropped := len(items) - len(encoded)
	q.items = slices.Clone(items[dropped:])
	if dropped > 0 {
		slog.Warn("Late file tracking spool full; evicted old reports", "count", dropped)
	}
	return nil
}

func writeLateTraceSpool(path string, data []byte) error {
	f, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		_ = os.Remove(path + ".tmp")
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err == nil {
		err = errors.Join(dir.Sync(), dir.Close())
	}
	if err != nil {
		slog.Warn("Could not sync the late file tracking spool directory", "error", err)
	}
	return nil
}

func (c *Client) collectLateTraces(ctx context.Context) {
	q := c.traceSpool
	tick := time.NewTicker(lateWatchPoll)
	defer tick.Stop()
	type collector func(context.Context, bool) (*fstrack.Report, error)
	prior := map[lateTraceKey]collector{}
	for ctx.Err() == nil {
		now := time.Now()
		if err := q.prune(now); err != nil {
			slog.Warn("Could not prune the late file tracking spool", "error", err)
		}
		next := map[lateTraceKey]collector{}
		for _, item := range q.snapshot() {
			if ctx.Err() != nil {
				return
			}
			if item.Watch == nil || c.opts.Spool.Tracer == nil || now.Sub(item.Queued) >= lateTraceTTL {
				continue
			}
			collect := prior[item.lateTraceKey]
			if collect == nil {
				collect = c.opts.Spool.LateCollector(*item.Watch)
			}
			pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			rep, err := collect(pctx, now.Sub(item.Queued) >= lateWatchWait)
			cancel()
			if err == nil && rep != nil {
				err = q.finish(item.lateTraceKey, traceMessage(rep, c.traceContext(item.Watch.Cwd)))
				if err == nil {
					continue
				}
			}
			if err != nil && ctx.Err() == nil {
				slog.Debug("Could not collect a late file tracking report yet", "id", item.ID, "error", err)
			}
			next[item.lateTraceKey] = collect
		}
		prior = next
		select {
		case <-ctx.Done():
			return
		case <-q.collectWake:
		case <-tick.C:
		}
	}
}

func (s *session) deliverLateTraces(ctx context.Context) {
	q := s.c.traceSpool
	tick := time.NewTicker(lateSendRetry)
	defer tick.Stop()
	sent := map[string]time.Time{}
	for ctx.Err() == nil {
		now := time.Now()
		next := map[string]time.Time{}
		for _, item := range q.snapshot() {
			if item.Device != s.deviceID || item.Trace == nil || now.Sub(item.Queued) >= lateTraceTTL {
				continue
			}
			at := sent[item.ID]
			if now.Sub(at) >= lateSendRetry {
				msg := protocol.LateTrace{Type: protocol.TypeTrace, ID: item.ID, Trace: item.Trace, Ack: true}
				if err := s.send(ctx, msg); err != nil {
					slog.Debug("Late file tracking report remains queued", "id", item.ID, "error", err)
					s.cancel()
					return
				}
				at = time.Now()
			}
			next[item.ID] = at
		}
		sent = next
		select {
		case <-ctx.Done():
			return
		case <-q.deliverWake:
		case <-tick.C:
		}
	}
}

func (c *Client) queueLateWatch(cmd *command, p *executor.Process, watch *executor.LateWatch) {
	if c.traceSpool == nil {
		slog.Warn("No spool for a late file tracking report", "id", cmd.id)
		return
	}
	if err := c.traceSpool.add(lateTraceKey{Device: watch.Device, ID: cmd.id}, watch); err != nil {
		slog.Warn("Could not queue a late file tracking report", "id", cmd.id, "error", err)
		return
	}
	p.ForgetLateWatch()
}
