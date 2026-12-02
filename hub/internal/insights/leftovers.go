package insights

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var _ hub.Leftovers = (*Service)(nil)

// lacksRoute is a plugin without the leftovers routes.
func lacksRoute(err error) bool {
	var pe *device.PluginError
	return errors.As(err, &pe) && (pe.Status == http.StatusNotFound && pe.Code != "unknown_path" || pe.Status == http.StatusMethodNotAllowed)
}

func leftoverItems(backendID string, l device.Leftovers) []hub.Leftover {
	out := make([]hub.Leftover, 0, len(l.Items))
	for _, x := range l.Items {
		it := hub.Leftover{BackendID: backendID, Chat: x.Chat, SessionID: cmp.Or(x.SessionID, x.Chat), ChatTitle: x.ChatTitle,
			Path: x.Path, Dir: x.Dir, Size: max(x.Size, 0), Time: x.Time, By: x.By, ByName: x.ByName, Tool: x.Tool,
			Command: x.Command, Machine: x.Machine}
		if x.Decision != nil {
			it.Decision = &hub.LeftoverDecision{Action: x.Decision.Action, Reason: x.Decision.Reason}
		}
		if x.User != nil {
			it.User = *x.User
		}
		switch {
		case it.User == "keep":
			it.Kept = hub.KeptByUser
		case it.Decision != nil && it.Decision.Action == "keep":
			it.Kept = hub.KeptByAgent
		}
		out = append(out, it)
	}
	return out
}

func report(items []hub.Leftover) hub.LeftoverReport {
	slices.SortStableFunc(items, func(a, b hub.Leftover) int {
		return cmp.Or(cmp.Compare(b.Size, a.Size), cmp.Compare(a.Path, b.Path))
	})
	out := hub.LeftoverReport{Items: items}
	for _, it := range items {
		out.TotalSize += it.Size
	}
	return out
}

// AllLeftovers lists the leftovers of every backend user may use. See
// hub.Leftovers.
func (s *Service) AllLeftovers(ctx context.Context, user string) (hub.LeftoverReport, error) {
	bs, err := s.opts.Access.Backends(ctx, user)
	if err != nil {
		return hub.LeftoverReport{}, err
	}
	items := make([][]hub.Leftover, len(bs))
	errs := make([]string, len(bs))
	var wg sync.WaitGroup
	for i, b := range bs {
		p := s.plugins[b.ID]
		if p == nil {
			continue
		}
		wg.Go(func() {
			l, err := s.readLeftovers(ctx, b.ID, p)
			switch {
			case ctx.Err() != nil:
			case lacksRoute(err):
			case err != nil:
				s.opts.Logger.Info("list leftovers", "backend", b.ID, "error", err.Error())
				if kept, ok := s.keptLeftovers(b.ID); ok {
					// The list from before, with no word of the failure: an
					// error never empties the page.
					items[i] = kept
				} else {
					errs[i] = pluginReason(err)
				}
			default:
				items[i] = leftoverItems(b.ID, l)
			}
		})
	}
	wg.Wait()
	var all []hub.Leftover
	for i := range bs {
		all = append(all, items[i]...)
	}
	out := report(append([]hub.Leftover{}, all...))
	for i, b := range bs {
		if errs[i] != "" {
			if out.Errors == nil {
				out.Errors = map[string]string{}
			}
			out.Errors[b.Name] = errs[i]
		}
	}
	return out, nil
}

// readLeftovers asks one backend's plugin for all its leftovers. The read
// has a context of its own, with the hub's timeout, so a page that gives up
// does not cancel it: it still ends in the kept list. A caller that is
// canceled returns at once.
func (s *Service) readLeftovers(ctx context.Context, backendID string, p *device.Plugin) (device.Leftovers, error) {
	type result struct {
		l   device.Leftovers
		err error
	}
	res := make(chan result, 1)
	go func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.opts.Timeout)
		defer cancel()
		l, err := p.Leftovers(cctx, "")
		if err == nil {
			s.keepLeftovers(backendID, leftoverItems(backendID, l))
		}
		res <- result{l, err}
	}()
	select {
	case r := <-res:
		return r.l, r.err
	case <-ctx.Done():
		return device.Leftovers{}, ctx.Err()
	}
}

// keepLeftovers keeps the last list a backend answered, which stands in for
// a list that fails later.
func (s *Service) keepLeftovers(backendID string, items []hub.Leftover) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kept == nil {
		s.kept = map[string][]hub.Leftover{}
	}
	s.kept[backendID] = slices.Clone(items)
}

func (s *Service) keptLeftovers(backendID string) ([]hub.Leftover, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, ok := s.kept[backendID]
	return slices.Clone(items), ok
}

func (s *Service) leftoverPlugin(ctx context.Context, user, backendID string) (*device.Plugin, error) {
	if err := s.opts.Access.Allowed(ctx, user, backendID); err != nil {
		return nil, err
	}
	p := s.plugins[backendID]
	if p == nil {
		return nil, hub.ErrFilesTooOld
	}
	return p, nil
}

// leftoverError turns a plugin refusal into a hub error.
func leftoverError(err error) error {
	var pe *device.PluginError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &pe) && pe.Code == "unknown_path":
		return hub.ErrLeftoverUnknown
	case errors.As(err, &pe) && pe.Code == "device_offline":
		return hub.ErrMediaOffline
	case errors.As(err, &pe) && (pe.Code == "delete_refused" || pe.Code == "bad_request"):
		return fmt.Errorf("%w: %s", hub.ErrLeftoverRefused, cmp.Or(pe.Message, pe.Code))
	case lacksRoute(err):
		return hub.ErrFilesTooOld
	}
	return errors.New(pluginReason(err))
}

// ChatLeftovers lists the leftovers of one chat. See hub.Leftovers.
func (s *Service) ChatLeftovers(ctx context.Context, user, backendID, sessionID string) (hub.LeftoverReport, error) {
	p, err := s.leftoverPlugin(ctx, user, backendID)
	if err != nil {
		return hub.LeftoverReport{}, err
	}
	cctx, cancel := context.WithTimeout(ctx, s.opts.Timeout)
	defer cancel()
	l, err := p.Leftovers(cctx, sessionID)
	if err != nil {
		return hub.LeftoverReport{}, leftoverError(err)
	}
	return report(leftoverItems(backendID, l)), nil
}

// DeleteLeftover deletes one leftover. See hub.Leftovers.
func (s *Service) DeleteLeftover(ctx context.Context, user, backendID, chat, path string) error {
	p, err := s.leftoverPlugin(ctx, user, backendID)
	if err != nil {
		return err
	}
	if chat == "" || path == "" {
		return fmt.Errorf("%w: chat and path are required", hub.ErrLeftoverRefused)
	}
	return leftoverError(p.DeleteLeftover(ctx, chat, path))
}

// KeepLeftovers marks leftovers as kept. See hub.Leftovers.
func (s *Service) KeepLeftovers(ctx context.Context, user, backendID, chat string, paths []string) ([]string, error) {
	p, err := s.leftoverPlugin(ctx, user, backendID)
	if err != nil {
		return nil, err
	}
	if chat == "" || len(paths) == 0 {
		return nil, fmt.Errorf("%w: chat and paths are required", hub.ErrLeftoverRefused)
	}
	cctx, cancel := context.WithTimeout(ctx, s.opts.Timeout)
	defer cancel()
	kept, err := p.KeepLeftovers(cctx, chat, paths)
	if err != nil {
		return nil, leftoverError(err)
	}
	if kept == nil {
		kept = []string{}
	}
	return kept, nil
}

var _ hub.LeftoverTidier = (*Service)(nil)

// TidyLeftovers asks the chat's plugin for its Tidy up review. See
// hub.LeftoverTidier.
func (s *Service) TidyLeftovers(ctx context.Context, user, backendID, chat string) (hub.LeftoverTidy, error) {
	p, err := s.leftoverPlugin(ctx, user, backendID)
	if err != nil {
		return hub.LeftoverTidy{}, err
	}
	if chat == "" {
		return hub.LeftoverTidy{}, fmt.Errorf("%w: chat is required", hub.ErrLeftoverRefused)
	}
	cctx, cancel := context.WithTimeout(ctx, s.opts.Timeout)
	defer cancel()
	t, err := p.TidyLeftovers(cctx, chat)
	var pe *device.PluginError
	switch {
	case errors.As(err, &pe) && pe.Code == "nothing_to_review":
		return hub.LeftoverTidy{}, hub.ErrNothingToReview
	case err != nil:
		return hub.LeftoverTidy{}, leftoverError(err)
	}
	return hub.LeftoverTidy{Chat: t.Chat, SessionID: cmp.Or(t.SessionID, chat), Kind: t.Kind, Text: t.Text}, nil
}
