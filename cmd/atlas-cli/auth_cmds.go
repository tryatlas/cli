package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tryatlas/cli/internal/auth"
	"github.com/tryatlas/cli/internal/hosts"
	"github.com/tryatlas/cli/internal/servercheck"
	"github.com/tryatlas/cli/internal/tui"
)

// newAuth is replaced in tests.
var newAuth = auth.New

func runLogin(cmd *cobra.Command, _ []string) error {
	srv := hosts.Cloud
	if cmd.Flags().Changed("server") {
		address, _ := cmd.Flags().GetString("server")
		plain, _ := cmd.Flags().GetBool("allow-http")
		var err error
		if srv, err = pickServer(cmd, address, plain); err != nil {
			return err
		}
	}
	return signIn(cmd, srv)
}

// pickServer takes a typed address to a server a person may sign in at. What
// they have to know first (it is somewhere else, the connection is not
// encrypted) is asked on a terminal, and without one an error that says how to
// go on.
func pickServer(cmd *cobra.Command, address string, allowHTTP bool) (hosts.Server, error) {
	errOut := cmd.ErrOrStderr()
	for range 3 { // a server may send the person on, not around in circles
		var ans servercheck.Answer
		_ = tui.Work(io.Discard, "Looking for an Atlas server", func(tui.StepFunc) (string, error) {
			ans = servercheck.Probe(cmd.Context(), address)
			return "", nil
		})
		switch ans.Kind {
		case servercheck.Ready:
			return ans.Server, nil
		case servercheck.Unencrypted:
			if allowHTTP {
				return ans.Server, nil
			}
			if !interactive() {
				return hosts.Server{}, fmt.Errorf("%s Pass --allow-http to go on", ans.Message)
			}
			fmt.Fprintln(errOut, "Warning:", ans.Message)
			if err := confirm(cmd, false, "Sign in to "+ans.Server.URL+" over this connection?"); errors.Is(err, tui.ErrCancelled) {
				return hosts.Server{}, errors.New("sign-in cancelled; nothing was saved")
			} else if err != nil {
				return hosts.Server{}, err
			}
			return ans.Server, nil
		case servercheck.Elsewhere:
			if !interactive() {
				return hosts.Server{}, fmt.Errorf("%s; to sign in there, pass --server %s", ans.Message, ans.Server.URL)
			}
			fmt.Fprintf(errOut, "Note: %s.\n", ans.Message)
			if err := confirm(cmd, false, "Sign in at "+ans.Server.URL+" instead?"); err != nil {
				return hosts.Server{}, err
			}
			address = ans.Server.URL
		default:
			return hosts.Server{}, errors.New(ans.Message)
		}
	}
	return hosts.Server{}, errors.New("this server keeps naming another address; check its APP_URL")
}

// signIn runs the device grant at srv and prints who signed in.
func signIn(cmd *cobra.Command, srv hosts.Server) error {
	a, err := newAuth()
	if err != nil {
		return err
	}
	if err := a.MayLogin(srv); err != nil { // before anything is asked of anyone
		return err
	}
	noBrowser, _ := cmd.Flags().GetBool("no-browser")
	out := cmd.OutOrStdout()
	if interactive() {
		var s *auth.Session
		if srv.SelfHosted() {
			fmt.Fprintf(out, "Signing in to %s\n", srv.URL)
		}
		err := tui.DeviceLogin(func(prompt func(tui.DevicePrompt)) (string, error) {
			var err error
			s, err = a.Login(cmd.Context(), srv, func(p auth.Prompt) {
				opened := !noBrowser && canOpenBrowser() && mayOpen(srv, p.VerificationURI) && openBrowser(p.VerificationURI) == nil
				prompt(tui.DevicePrompt{URL: p.VerificationURI, Code: p.UserCode, Expires: p.ExpiresAt, Opened: opened})
			})
			if err != nil {
				return "", err
			}
			if s != nil && s.Identity != nil {
				return fmt.Sprintf("%s <%s>", s.Identity.Name, s.Identity.Email), nil
			}
			return "you", nil
		})
		if err != nil {
			return err
		}
		fmt.Fprintln(out)
		printIdentity(out, s, a.Store.Path())
		return nil
	}
	s, err := a.Login(cmd.Context(), srv, func(p auth.Prompt) {
		where := ""
		if srv.SelfHosted() {
			where = " to " + srv.Label()
		}
		fmt.Fprintf(out, "To sign in%s, open %s and enter the code:\n\n    %s\n\n", where, p.VerificationURI, p.UserCode)
		if !noBrowser && canOpenBrowser() && mayOpen(srv, p.VerificationURI) {
			if openBrowser(p.VerificationURI) == nil {
				fmt.Fprintln(out, "(opened your browser)")
			}
		}
		fmt.Fprintf(out, "Waiting for approval (the code expires at %s)…\n", p.ExpiresAt.Local().Format("15:04"))
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(out)
	printIdentity(out, s, a.Store.Path())
	return nil
}

// serverLine is a server in full: its address is always shown whole.
func serverLine(s hosts.Server) string {
	if s.SelfHosted() {
		return s.URL
	}
	return s.Label()
}

func runLogout(cmd *cobra.Command, _ []string) error {
	a, err := newAuth()
	if err != nil {
		return err
	}
	return tui.Work(cmd.OutOrStdout(), "Signing out", func(tui.StepFunc) (string, error) {
		confirmed, err := a.Logout(cmd.Context())
		switch {
		case errors.Is(err, auth.ErrSignedOut):
			return "Not signed in.", nil
		case err != nil:
			return "", err
		case confirmed:
			return "Signed out.", nil
		}
		return "Signed out on this machine. The server did not confirm the session ended; it expires on its own.", nil
	})
}

func runWhoami(cmd *cobra.Command, _ []string) error {
	a, err := newAuth()
	if err != nil {
		return err
	}
	refresh, _ := cmd.Flags().GetBool("refresh")
	s, err := a.Session()
	if err != nil {
		return err
	}
	if refresh {
		var r *auth.Session
		var rerr error
		_ = tui.Work(io.Discard, "Refreshing your profile", func(tui.StepFunc) (string, error) {
			r, rerr = a.Refresh(cmd.Context())
			return "", nil
		})
		if errors.Is(rerr, auth.ErrSignedOut) {
			return rerr
		}
		if r != nil {
			s = r
		}
		if rerr != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), "atlas-cli: could not refresh:", rerr)
		}
	}
	printIdentity(cmd.OutOrStdout(), s, a.Store.Path())
	return nil
}

func runOrgList(cmd *cobra.Command, _ []string) error {
	a, err := newAuth()
	if err != nil {
		return err
	}
	var s *auth.Session
	_ = tui.Work(io.Discard, "Fetching your organisations", func(tui.StepFunc) (string, error) {
		s, err = a.Refresh(cmd.Context())
		return "", nil
	})
	if errors.Is(err, auth.ErrSignedOut) {
		return err
	}
	if s == nil {
		return err
	}
	if err != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), "atlas-cli: showing the stored list; could not refresh:", err)
	}
	printOrgs(cmd.OutOrStdout(), s)
	return nil
}

func runOrgUse(cmd *cobra.Command, args []string) error {
	a, err := newAuth()
	if err != nil {
		return err
	}
	id := args[0]
	if id == "none" {
		id = ""
	}
	s, err := a.SetActiveOrg(id)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if id == "" {
		tui.Done(out, "No organisation pinned.")
		return nil
	}
	if s.ActiveOrgID() != id {
		fmt.Fprintf(cmd.ErrOrStderr(), "atlas-cli: %s is not in your organisation list; pinned anyway. Run atlas-cli org list to refresh it.\n", id)
	}
	tui.Done(out, "Active organisation: "+orgLabel(s, id))
	return nil
}

func runOrgCreate(cmd *cobra.Command, args []string) error {
	a, err := newAuth()
	if err != nil {
		return err
	}
	s, err := a.Session()
	if err != nil {
		return err
	}
	name := strings.TrimSpace(args[0])
	slug, _ := cmd.Flags().GetString("slug")
	if slug == "" {
		slug = slugify(name)
	}
	if slug == "" {
		return fmt.Errorf("cannot make a handle from %q; pass --slug", name)
	}
	ctx := cmd.Context()
	c := a.For(s.Server)
	return tui.Work(cmd.OutOrStdout(), "Creating "+name, func(step tui.StepFunc) (string, error) {
		step("checking the handle " + slug)
		free, err := c.CheckSlug(ctx, s.SessionToken, slug)
		if err != nil {
			return "", err
		}
		if !free {
			return "", fmt.Errorf("the handle %q is taken; pass another with --slug", slug)
		}
		step("creating the organisation")
		created, err := c.CreateOrg(ctx, s.SessionToken, name, slug)
		if err != nil {
			var f *auth.Failure
			if errors.As(err, &f) && f.Kind == auth.Denied {
				return "", errors.New("couldn't create it: that organisation name or handle may already be taken")
			}
			return "", err
		}
		step("refreshing your organisations")
		if _, err := a.Refresh(ctx); err != nil && !errors.Is(err, auth.ErrSignedOut) {
			fmt.Fprintln(cmd.ErrOrStderr(), "atlas-cli: created, but could not refresh the list:", err)
		}
		return fmt.Sprintf("Created %s (%s). Run atlas-cli org use %s to make it active.", created.Name, created.ID, created.ID), nil
	})
}

var slugJunk = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(name string) string {
	return strings.Trim(slugJunk.ReplaceAllString(strings.ToLower(name), "-"), "-")
}

func printIdentity(w io.Writer, s *auth.Session, path string) {
	if s == nil {
		return
	}
	if interactive() {
		tui.Header(w, "account")
		tui.Section(w, "Signed in")
		if id := s.Identity; id != nil {
			tui.Field(w, "Name", tui.Default.Bold.Render(id.Name))
			tui.Field(w, "Email", id.Email)
			tui.Field(w, "User id", tui.Default.Faint.Render(id.ID))
		} else {
			tui.Field(w, "Profile", "not fetched yet (atlas-cli whoami --refresh)")
		}
		tui.Field(w, "Server", serverLine(s.Server))
		printOrgs(w, s)
		tui.Section(w, "On this machine")
		tui.Field(w, "Session file", tui.Default.Faint.Render(path))
		return
	}
	if id := s.Identity; id != nil {
		fmt.Fprintf(w, "Signed in as %s <%s> (%s)\n", id.Name, id.Email, id.ID)
	} else {
		fmt.Fprintln(w, "Signed in (profile not fetched yet; run atlas-cli whoami --refresh)")
	}
	fmt.Fprintf(w, "Server: %s\n", serverLine(s.Server))
	printOrgs(w, s)
	fmt.Fprintf(w, "Session file: %s\n", path)
}

func printOrgs(w io.Writer, s *auth.Session) {
	id := s.Identity
	if interactive() && id != nil && id.Orgs != nil && len(*id.Orgs) > 0 {
		tui.Section(w, "Organisations")
		var rows [][]string
		for _, o := range *id.Orgs {
			role := ""
			if o.Role != nil {
				role = string(*o.Role)
			}
			state := tui.Default.Off.Render("○")
			if o.ID == s.ActiveOrgID() {
				state = tui.Default.Success.Render("●") + " active"
			}
			rows = append(rows, []string{o.Name, tui.Default.Faint.Render(o.ID), role, state})
		}
		fmt.Fprint(w, tui.Table([]string{"name", "id", "role", ""}, rows))
		return
	}
	switch {
	case id == nil || id.Orgs == nil:
		fmt.Fprintln(w, "Organisations: not known yet")
		return
	case len(*id.Orgs) == 0:
		fmt.Fprintln(w, "Organisations: none")
		return
	}
	active := s.ActiveOrgID()
	fmt.Fprintln(w, "Organisations:")
	for _, o := range *id.Orgs {
		mark := " "
		if o.ID == active {
			mark = "*"
		}
		role := ""
		if o.Role != nil {
			role = "  " + string(*o.Role)
		}
		fmt.Fprintf(w, "  %s %s (%s)%s\n", mark, o.Name, o.ID, role)
	}
}

func orgLabel(s *auth.Session, id string) string {
	if s.Identity != nil && s.Identity.Orgs != nil {
		for _, o := range *s.Identity.Orgs {
			if o.ID == id {
				return fmt.Sprintf("%s (%s)", o.Name, o.ID)
			}
		}
	}
	return id
}

// canOpenBrowser is false on a server: over SSH or without a display.
func canOpenBrowser() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false
	}
	switch runtime.GOOS {
	case "darwin":
		return true
	case "linux":
		return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
	}
	return false
}

// mayOpen reports whether the approval page a server named is opened unasked:
// a web page, and for a self-hosted server one of its own. Any other is only
// printed.
func mayOpen(srv hosts.Server, page string) bool {
	u, err := url.Parse(page)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if !srv.SelfHosted() {
		return true
	}
	at, err := hosts.ParseAddress(page)
	return err == nil && at == srv.URL
}

// openBrowser opens the plain verification URL, never the one carrying the code.
func openBrowser(url string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	c := exec.CommandContext(context.Background(), name, url) //nolint:gosec // G204: the URL is the auth server's verification_uri
	c.Stdout, c.Stderr = io.Discard, io.Discard
	return c.Start()
}
