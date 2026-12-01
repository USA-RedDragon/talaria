package device

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/USA-RedDragon/talaria/internal/allowlist"
	"github.com/USA-RedDragon/talaria/internal/browser/transfer"
	"github.com/USA-RedDragon/talaria/protocol"
)

// browserOp runs one browser operation: upload and download move files
// between the device's folders and the extension (internal/browser/
// transfer); every other operation goes to the extension as it is.
func (c *Client) browserOp(ctx context.Context, op string, args json.RawMessage) (json.RawMessage, error) {
	switch op {
	case "upload":
		return transfer.Upload(ctx, c.opts.Browser, args, c.uploadSource)
	case "download":
		return transfer.Download(ctx, c.opts.Browser, args, c.downloadFile)
	}
	return c.opts.Browser.Call(ctx, op, args)
}

// uploadSource opens a file of an upload with the rules of file_read: an
// absolute, clean path in the device's folders, no symbolic link, one hard
// link.
func (c *Client) uploadSource(wire string) (transfer.Source, error) {
	f, fi, _, ferr := c.openFile(wire)
	if ferr != nil {
		if ferr.code == protocol.FileNotFound {
			return transfer.Source{}, &transfer.RefusedError{Msg: wire + ": no such file"}
		}
		return transfer.Source{}, &transfer.RefusedError{Msg: wire + ": " + ferr.msg}
	}
	return transfer.Source{File: f, Size: fi.Size(), Path: wire}, nil
}

// downloadFile creates the file a download writes. path is a folder in the
// device's folders, or a file path there; "" is the Downloads folder of the
// first allowed folder, else that folder. An existing file is never
// replaced: the name gets " (1)" and so on.
func (c *Client) downloadFile(wire, name string) (*os.File, string, error) {
	local := wire
	if ws := c.opts.WinShell; ws != nil && wire != "" {
		l, err := ws.FromWire(wire)
		if err != nil {
			return nil, "", &transfer.RefusedError{Msg: err.Error()}
		}
		local = l
	}
	var dir string
	switch {
	case local == "":
		roots := c.opts.Allow.Roots()
		if len(roots) == 0 {
			return nil, "", &transfer.RefusedError{Msg: "this device allows no folders"}
		}
		dir = roots[0]
		if d, err := c.opts.Allow.Check(filepath.Join(roots[0], "Downloads")); err == nil {
			dir = d
		}
	case !filepath.IsAbs(local):
		return nil, "", &transfer.RefusedError{Msg: "the path must be absolute"}
	default:
		if d, err := c.opts.Allow.Check(local); err == nil {
			if fi, serr := os.Stat(d); serr == nil && fi.IsDir() {
				dir = d
				break
			}
		}
		d, err := c.opts.Allow.Check(filepath.Dir(filepath.Clean(local)))
		switch {
		case errors.Is(err, allowlist.ErrOutside):
			return nil, "", &transfer.RefusedError{Msg: wire + " is outside the folders this device allows"}
		case errors.Is(err, fs.ErrNotExist):
			return nil, "", &transfer.RefusedError{Msg: filepath.Dir(wire) + ": no such folder"}
		case err != nil:
			return nil, "", err
		}
		dir, name = d, transfer.CleanName(filepath.Base(local))
	}
	f, err := transfer.CreateIn(dir, name)
	if err != nil {
		return nil, "", err
	}
	where := f.Name()
	if ws := c.opts.WinShell; ws != nil {
		where = ws.ToWire(where)
	}
	return f, where, nil
}
