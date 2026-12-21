package fstrack

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// ProtocolVersion is the version of the socket protocol. A client and a
// service of different versions do not talk.
const ProtocolVersion = 1

// DefaultSocket is where the service listens.
const DefaultSocket = "/run/talaria-fstrack/fstrack.sock"

// The modes a service reports.
const (
	// ModeLSM runs the hooks as BPF LSM programs.
	ModeLSM = "lsm"
	// ModeFentry runs them as fentry programs, on kernels that do not
	// run the bpf LSM.
	ModeFentry = "fentry"
	// ModeUnavailable means the programs could not be loaded; the reason
	// says why.
	ModeUnavailable = "unavailable"
)

// maxLine is the longest request or response line.
const maxLine = 64 << 20

var (
	// ErrRefused is returned for a request the service does not allow.
	ErrRefused = errors.New("refused")
	// ErrNoWatch is returned (it is also a refusal) for an unwatch of an id
	// the service does not hold: the service restarted since the watch began,
	// and its watches live in memory.
	ErrNoWatch = fmt.Errorf("%w: no such watch", ErrRefused)
	// ErrUnavailable is returned for a watch on a service that could not
	// load its programs.
	ErrUnavailable = errors.New("file tracking is unavailable")
	// ErrClosed is returned once the event source is closed.
	ErrClosed = errors.New("closed")
)

// Request is one line a client sends.
type Request struct {
	Op      string `json:"op"`
	Version int    `json:"version,omitempty"`
	Cgroup  string `json:"cgroup,omitempty"`
	ID      string `json:"id,omitempty"`
	Retain  bool   `json:"retain,omitempty"`
}

// Response is the service's answer line.
type Response struct {
	OK      bool    `json:"ok"`
	Error   string  `json:"error,omitempty"`
	Code    string  `json:"code,omitempty"`
	Version int     `json:"version,omitempty"`
	Server  string  `json:"server,omitempty"`
	Mode    string  `json:"mode,omitempty"`
	Reason  string  `json:"reason,omitempty"`
	ID      string  `json:"id,omitempty"`
	Report  *Report `json:"report,omitempty"`
	Watches int     `json:"watches,omitempty"`
	Units   []Unit  `json:"units,omitempty"`
}

// The response codes of errors.
const (
	codeRefused     = "refused"
	codeNoWatch     = "nowatch"
	codeUnavailable = "unavailable"
)

// Report is what a watch found when it ended.
type Report struct {
	Result
	// Mode is the service's mode; the Tracer sets it.
	Mode string `json:"mode,omitempty"`
	// Lost counts the watch's events the programs could not deliver.
	Lost uint64 `json:"lost,omitempty"`
	// Incomplete is true when the report may miss paths: events were
	// lost, the watch reached its limit, or the drain timed out.
	Incomplete bool `json:"incomplete,omitempty"`
	// Notes say what the service could not prove, for people to read: for
	// example a container that started during the command but whose link
	// to it was not proven, so its files are not attributed.
	Notes []string `json:"notes,omitempty"`
	// Units are the cgroups outside the command's own that the service
	// proved the command started (a systemd-run unit, a container) and
	// whose files it gave to the watch.
	Units []Unit `json:"units,omitempty"`
}

// Unit is a cgroup a watched command started outside its own cgroup: its
// path (as in /proc/<pid>/cgroup) and its id, the inode of its directory,
// which a later cgroup of the same name does not share.
type Unit struct {
	Cgroup string `json:"cgroup"`
	ID     uint64 `json:"id"`
}

// Client talks to the service over one connection. It is safe for
// concurrent use; requests go one at a time.
type Client struct {
	mu    sync.Mutex
	conn  net.Conn
	rd    *bufio.Reader
	hello Response
}

// Dial connects to the service at socket and says hello.
func Dial(ctx context.Context, socket string) (*Client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	c, err := NewClient(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

// NewClient says hello on conn, for at most 10 seconds.
func NewClient(ctx context.Context, conn net.Conn) (*Client, error) {
	c := &Client{conn: conn, rd: bufio.NewReaderSize(conn, 64<<10)}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	r, err := c.call(ctx, Request{Op: "hello", Version: ProtocolVersion})
	if err != nil {
		return nil, err
	}
	if r.Version != ProtocolVersion {
		return nil, fmt.Errorf("the file tracking service speaks protocol %d, this talaria %d: update both", r.Version, ProtocolVersion)
	}
	c.hello = r
	return c, nil
}

// Mode is the service's mode.
func (c *Client) Mode() string { return c.hello.Mode }

// Reason says why the service is unavailable.
func (c *Client) Reason() string { return c.hello.Reason }

// ServerVersion is the talaria version of the service.
func (c *Client) ServerVersion() string { return c.hello.Server }

// Close closes the connection. Its watches stay for a while, so that
// another connection of the same user can end them.
func (c *Client) Close() error { return c.conn.Close() }

// Watch starts watching the cgroup at path (as in /proc/<pid>/cgroup)
// and returns the watch's id.
func (c *Client) Watch(ctx context.Context, cgroup string) (string, error) {
	r, err := c.call(ctx, Request{Op: "watch", Cgroup: cgroup})
	if err != nil {
		return "", err
	}
	return r.ID, nil
}

// Unwatch ends the watch id once every event the kernel already has is
// read, and returns what it found.
func (c *Client) Unwatch(ctx context.Context, id string) (*Report, error) {
	return c.unwatch(ctx, id, false)
}

func (c *Client) unwatch(ctx context.Context, id string, retain bool) (*Report, error) {
	r, err := c.call(ctx, Request{Op: "unwatch", ID: id, Retain: retain})
	if err != nil {
		return nil, err
	}
	if r.Report == nil {
		return nil, errors.New("the file tracking service sent no report")
	}
	return r.Report, nil
}

// Adopted lists the cgroups the service proved the watch id's command
// started outside its own cgroup, once every event the kernel already has
// is read. The watch goes on. A service older than this op answers with an
// error.
func (c *Client) Adopted(ctx context.Context, id string) ([]Unit, error) {
	r, err := c.call(ctx, Request{Op: "adopted", ID: id})
	if err != nil {
		return nil, err
	}
	return r.Units, nil
}

func (c *Client) call(ctx context.Context, req Request) (Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.conn.SetDeadline(dl)
		defer func() { _ = c.conn.SetDeadline(time.Time{}) }()
	}
	b, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	if _, err := c.conn.Write(append(b, '\n')); err != nil {
		return Response{}, err
	}
	line, err := readLine(c.rd)
	if err != nil {
		return Response{}, err
	}
	var r Response
	if err := json.Unmarshal(line, &r); err != nil {
		return Response{}, fmt.Errorf("the file tracking service sent %w", err)
	}
	if !r.OK {
		switch r.Code {
		case codeNoWatch:
			return r, fmt.Errorf("%w: %s", ErrNoWatch, strings.TrimPrefix(r.Error, ErrRefused.Error()+": "))
		case codeRefused:
			return r, fmt.Errorf("%w: %s", ErrRefused, strings.TrimPrefix(r.Error, ErrRefused.Error()+": "))
		case codeUnavailable:
			return r, fmt.Errorf("%w: %s", ErrUnavailable, strings.TrimPrefix(r.Error, ErrUnavailable.Error()+": "))
		}
		return r, errors.New(r.Error)
	}
	return r, nil
}

// readLine reads one line of at most maxLine bytes.
func readLine(rd *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		chunk, err := rd.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > maxLine {
			return nil, errors.New("line too long")
		}
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}
