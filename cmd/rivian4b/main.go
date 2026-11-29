// rivian4b is the cloud probe of the HA plan (section 10, test 4b): a separate small binary, not a rivolt subcommand, so no chart or image can
// ever start it by mistake and rivolt's main() is untouched. It reads the email, the password and (when asked) the OTP from stdin, never from
// argv or the environment, and prints statuses, counts and close codes only.
//
//	kubectl exec -it POD -- /tmp/rivian4b [--stream 2m]      (the owner, in their own terminal)
//
// It asks for the email, then the password (not echoed on a terminal), then the OTP when Rivian asks. All prompts go to stderr. Exit 0 means the probe ran
// (read "result:"); exit 2 is a usage error.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"golang.org/x/term"

	"github.com/apohor/rivolt/internal/rivian"
)

func main() {
	fs := flag.NewFlagSet("rivian4b", flag.ContinueOnError)
	stream := fs.Duration("stream", 2*time.Minute, "how long to hold the subscription (at most 2m)")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "rivian4b: no arguments expected")
		os.Exit(2)
	}
	in := bufio.NewReader(os.Stdin)
	read := rivian.ReadLineFrom(in)
	interactive := term.IsTerminal(int(os.Stdin.Fd()))
	fmt.Fprint(os.Stderr, "Rivian email: ")
	email, err := read()
	if err != nil || email == "" {
		fmt.Fprintln(os.Stderr, "rivian4b: an email is required")
		os.Exit(2)
	}
	fmt.Fprint(os.Stderr, "Rivian password (not shown): ")
	var password string
	if interactive {
		pw, perr := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		password, err = string(pw), perr
	} else {
		password, err = read()
	}
	if err != nil || password == "" {
		fmt.Fprintln(os.Stderr, "rivian4b: a password is required")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	rep, err := rivian.RunProbe(ctx, email, password, rivian.ProbeOptions{
		Stream: *stream, Out: os.Stdout, Version: "cloud-probe",
		ReadOTP: func() (string, error) {
			fmt.Fprintln(os.Stderr, "OTP required: type the code and press Enter")
			return read()
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "rivian4b:", err)
		os.Exit(2)
	}
	rep.Print(os.Stdout)
}
