package web_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// inner holds the wrapped computers one level down, so that diskComputers
// can have a Computers method of its own.
type inner struct{ hub.Computers }

// diskComputers adds a disk report to the computers it wraps.
type diskComputers struct {
	inner
	disk *hub.DiskUsage
}

// Computers is the wrapped list with the disk report on the online ones.
func (d diskComputers) Computers(ctx context.Context, user string) ([]hub.Computer, error) {
	cs, err := d.inner.Computers.Computers(ctx, user)
	for i := range cs {
		if cs[i].Online {
			cs[i].Disk = d.disk
		}
	}
	return cs, err
}

func TestComputersCarryDiskAndThresholds(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	e := setupComputersWith(t, func(c hub.Computers) hub.Computers {
		return diskComputers{inner: inner{c}, disk: &hub.DiskUsage{Free: 3_200_000_000, Total: 1_800_000_000_000, Path: "/home/alice", At: at}}
	}, func(cfg *config.Config) { cfg.Device.DiskWarnPercent, cfg.Device.DiskWarnFreeGB = 7, 30 })
	c := client(t)
	login(t, e.hubEnv, c)
	var computers []struct {
		ID   string `json:"id"`
		Disk *struct {
			Free  uint64    `json:"free"`
			Total uint64    `json:"total"`
			Path  string    `json:"path"`
			At    time.Time `json:"at"`
		} `json:"disk"`
	}
	if s := apiJSON(t, c, http.MethodGet, e.url+"/api/computers", "", nil, &computers); s != http.StatusOK || len(computers) != 1 {
		t.Fatalf("computers = %d %+v", s, computers)
	}
	d := computers[0].Disk
	if d == nil || d.Free != 3_200_000_000 || d.Total != 1_800_000_000_000 || d.Path != "/home/alice" || !d.At.Equal(at) {
		t.Fatalf("disk = %+v", d)
	}
	var me map[string]any
	if s := apiJSON(t, c, http.MethodGet, e.url+"/api/me", "", nil, &me); s != http.StatusOK {
		t.Fatalf("me = %d", s)
	}
	warn, _ := me["disk_warn"].(map[string]any)
	if warn["percent"] != float64(7) || warn["free_gb"] != float64(30) {
		t.Fatalf("disk_warn = %v", me["disk_warn"])
	}
}

func TestComputerWithoutDiskReportHasNoDiskField(t *testing.T) {
	t.Parallel()
	e := setupComputers(t)
	c := client(t)
	login(t, e.hubEnv, c)
	var computers []map[string]any
	if s := apiJSON(t, c, http.MethodGet, e.url+"/api/computers", "", nil, &computers); s != http.StatusOK || len(computers) != 1 {
		t.Fatalf("computers = %d %v", s, computers)
	}
	if _, ok := computers[0]["disk"]; ok {
		t.Fatalf("disk present without a report: %v", computers[0])
	}
}
