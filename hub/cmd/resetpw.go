package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/auth"
	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// publicURLEnv is the variable of the setting the hub requires.
const publicURLEnv = "HUB_HTTP_PUBLIC_URL"

// Errors of the reset-password command.
var (
	errNoAccount        = errors.New("no account has that name or email; run reset-password --list to see the names")
	errAmbiguousAccount = errors.New("more than one account has that email; give the account name instead (reset-password --list shows them)")
	errPasswordMismatch = errors.New("the two passwords differ")
	errNoTTY            = errors.New("stdin is not a terminal: pipe the new password in with --password-stdin")
)

// resetOptions is what resetPassword does and where it reads and writes.
type resetOptions struct {
	// Who is an account name or an email.
	Who        string
	List       bool
	UnlockOnly bool
	// Password returns the new password.
	Password func() (string, error)
	Out      io.Writer
}

// findAccount returns the account named who (the login name, any case),
// or else the one account with that email.
func findAccount(ctx context.Context, st *store.Store, who string) (store.Account, error) {
	who = strings.ToLower(strings.TrimSpace(who))
	all, err := st.Accounts(ctx)
	if err != nil {
		return store.Account{}, fmt.Errorf("list accounts: %w", err)
	}
	var byEmail []store.Account
	for _, a := range all {
		if who != "" && strings.ToLower(a.Name) == who {
			return a, nil
		}
		if who != "" && strings.EqualFold(strings.TrimSpace(a.Email), who) {
			byEmail = append(byEmail, a)
		}
	}
	switch len(byEmail) {
	case 0:
		return store.Account{}, errNoAccount
	case 1:
		return byEmail[0], nil
	}
	return store.Account{}, errAmbiguousAccount
}

// resetPassword runs the command against an open store.
func resetPassword(ctx context.Context, st *store.Store, o resetOptions) error {
	if o.List {
		all, err := st.Accounts(ctx)
		if err != nil {
			return fmt.Errorf("list accounts: %w", err)
		}
		for _, a := range all {
			fmt.Fprintf(o.Out, "%s\t%s\tadmin=%t\tlocked=%t\n", a.Name, a.Email, a.Admin, a.Locked(time.Now()))
		}
		return nil
	}
	a, err := findAccount(ctx, st, o.Who)
	if err != nil {
		return err
	}
	if o.UnlockOnly {
		if err := st.UpdateAccount(ctx, a.Name, store.AccountUpdate{Unlock: true}); err != nil {
			return fmt.Errorf("unlock %s: %w", a.Name, err)
		}
		fmt.Fprintf(o.Out, "Unlocked the account. Log in with the name: %s\n", a.Name)
		return nil
	}
	pw, err := o.Password()
	if err != nil {
		return err
	}
	if err := auth.CheckPassword(pw, a.Name); err != nil {
		return err
	}
	hash, err := auth.NewHasher(auth.DefaultParams(), 1).Hash(ctx, pw)
	if err != nil {
		return fmt.Errorf("hash the password: %w", err)
	}
	if err := st.UpdateAccount(ctx, a.Name, store.AccountUpdate{PasswordHash: &hash}); err != nil {
		return fmt.Errorf("save the password of %s: %w", a.Name, err)
	}
	fmt.Fprintf(o.Out, "Password changed; failed tries and the lockout are cleared and every session of the account ended.\nLog in with the name: %s\n", a.Name)
	return nil
}

// stdinPassword reads the password from the first line of r.
func stdinPassword(r io.Reader) func() (string, error) {
	return func() (string, error) {
		line, err := bufio.NewReader(r).ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || line == "") {
			return "", fmt.Errorf("read the password from stdin: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
}

// ttyPassword asks twice on the terminal, with no echo.
func ttyPassword(in *os.File, out io.Writer) func() (string, error) {
	return func() (string, error) {
		if !term.IsTerminal(int(in.Fd())) {
			return "", errNoTTY
		}
		ask := func(prompt string) (string, error) {
			fmt.Fprint(out, prompt)
			b, err := term.ReadPassword(int(in.Fd()))
			fmt.Fprintln(out)
			return string(b), err
		}
		a, err := ask("New password: ")
		if err != nil {
			return "", err
		}
		b, err := ask("Again: ")
		if err != nil {
			return "", err
		}
		if a != b {
			return "", errPasswordMismatch
		}
		return a, nil
	}
}

func newResetPasswordCommand() *cobra.Command {
	var fromStdin, unlockOnly, list bool
	cmd := &cobra.Command{
		Use:   "reset-password [name-or-email]",
		Short: "Set a new password for a local account, from a shell on the hub's host",
		Long: `Set a new password for a local account by its login name or email. It clears the
account's failed tries and lockout and ends its sessions. It needs no other
admin and works while the hub runs. Run it as the user that owns the database.

It reads the same settings as the hub (flags, HUB_* variables, config file).
The password is asked twice on the terminal, or read from stdin with
--password-stdin; it is never an argument.`,
		Example: `  talaria-hub reset-password tucker
  echo "$NEW" | talaria-hub reset-password tucker --password-stdin
  talaria-hub reset-password --list`,
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
	}
	cmd.Flags().BoolVar(&fromStdin, "password-stdin", false, "Read the new password from the first line of stdin instead of asking")
	cmd.Flags().BoolVar(&unlockOnly, "unlock-only", false, "Only clear the lockout and failed tries; keep the password")
	cmd.Flags().BoolVar(&list, "list", false, "List the accounts (name, email, admin, locked) and exit")
	loader := config.NewLoader(cmd.Flags())
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !list && len(args) != 1 {
			return errors.New("give the account name or email (or --list)")
		}
		if fromStdin && unlockOnly {
			return errors.New("--unlock-only takes no password")
		}
		// The hub's config requires http.public_url, which this command never
		// uses, and a container console does not have the hub's environment.
		if _, ok := os.LookupEnv(publicURLEnv); !ok {
			_ = os.Setenv(publicURLEnv, "http://localhost")
			defer func() { _ = os.Unsetenv(publicURLEnv) }()
		}
		cfg, err := loader.Load()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}
		if cfg.Store.Driver != config.DriverPostgres {
			if _, err := os.Stat(cfg.Store.Path); err != nil {
				return fmt.Errorf("no hub database at %s (%w): set HUB_STORE_PATH or store.path to the one the hub uses", cfg.Store.Path, err)
			}
		}
		ctx, stop := signalContext()
		defer stop()
		st, err := openStore(ctx, &cfg.Store)
		if err != nil {
			return err
		}
		defer st.Close()
		if cfg.Auth.Mode != config.AuthLocal && !list {
			fmt.Fprintf(cmd.ErrOrStderr(), "note: auth.mode is %q, so the hub does not ask for this password\n", cfg.Auth.Mode)
		}
		o := resetOptions{List: list, UnlockOnly: unlockOnly, Out: cmd.OutOrStdout()}
		if len(args) > 0 {
			o.Who = args[0]
		}
		if fromStdin {
			o.Password = stdinPassword(cmd.InOrStdin())
		} else {
			o.Password = ttyPassword(os.Stdin, cmd.ErrOrStderr())
		}
		return resetPassword(ctx, st, o)
	}
	return cmd
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
}
