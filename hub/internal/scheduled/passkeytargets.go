package scheduled

import (
	"cmp"
	"context"
	"strings"

	"github.com/USA-RedDragon/talaria/passkeygrant"
)

func (s *Service) PasskeyJobs(ctx context.Context, user, backendID, deviceID string) ([]passkeygrant.Target, error) {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := s.call(ctx)
	defer cancel()
	jobs, err := b.c.list(ctx)
	if err != nil {
		return nil, err
	}
	var home string
	for _, j := range jobs {
		if j.HermesHome != "" {
			home = string(j.HermesHome)
			break
		}
	}
	ch := s.readChoices(ctx, b, home)
	var out []passkeygrant.Target
	for _, j := range jobs {
		id := string(j.ID)
		choice, ok := ch.Jobs[id]
		if !ok || choice.User != user || choice.DeviceID != deviceID || isDraft(j) || j.managed() || !b.visible(user, j, ch) || j.State == stateCompleted {
			continue
		}
		name := strings.TrimSpace(string(j.Name))
		schedule := cmp.Or(string(j.ScheduleDisplay), string(j.Schedule.Display), string(j.Schedule.Expr))
		if id != "" && name != "" && schedule != "" {
			out = append(out, passkeygrant.Target{Kind: passkeygrant.TargetJob, ID: id, Name: name, Schedule: schedule})
		}
	}
	return out, nil
}
