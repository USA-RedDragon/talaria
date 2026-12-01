//go:build !linux

package cmd

import (
	"context"

	"github.com/USA-RedDragon/talaria/internal/config"
)

func fstrackServe(context.Context, *config.Config, string) error { return errNotLinux }
