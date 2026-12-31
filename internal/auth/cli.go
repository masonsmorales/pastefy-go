package auth

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Usage texts, as the Java server's picocli printed them.
const (
	adminCommands = `  -h, --help      Show this help message and exit.
  -V, --version   Print version information and exit.
Commands:
  set-password  Set a local account's password (creates the admin account if it
                  doesn't exist). Prompts without echo; the password is never
                  printed or logged.
`
	setPasswordUsage = `Usage: pastefy admin set-password [-hV] [--stdin] [-u=<username>]
Set a local account's password (creates the admin account if it doesn't exist).
Prompts without echo; the password is never printed or logged.
  -h, --help      Show this help message and exit.
      --stdin     Read the password from the first line of standard input
                    instead of prompting (for scripts)
  -u, --username=<username>
                  Local username (default: PASTEFY_LOCAL_ADMIN_USERNAME or
                    admin)
  -V, --version   Print version information and exit.
`
)

// adminIO is where the admin command reads and writes (replaced in tests).
type adminIO struct {
	in       io.Reader
	out, err io.Writer
	// readPassword prompts without echo; nil when there is no terminal.
	readPassword func(prompt string) (string, error)
}

func osAdminIO() adminIO {
	cio := adminIO{in: os.Stdin, out: os.Stdout, err: os.Stderr}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		cio.readPassword = func(prompt string) (string, error) {
			// The prompt goes to the terminal; the typed password is not echoed
			fmt.Fprint(os.Stderr, prompt)
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(os.Stderr)
			return string(b), err
		}
	}
	return cio
}

// adminCommand is "pastefy admin": manage local accounts.
func adminCommand() app.Command {
	return app.Command{
		Name:        "admin",
		Description: "Manage local accounts",
		Run: func(a *app.App, args []string) int {
			return runAdmin(NewLocal(a), args, osAdminIO())
		},
	}
}

func runAdmin(l *Local, args []string, cio adminIO) int {
	if len(args) == 0 {
		// picocli's usage() without the parent command's name
		fmt.Fprint(cio.out, "Usage: admin [-hV] [COMMAND]\nManage local accounts\n"+adminCommands)
		return 0
	}
	switch args[0] {
	case "-h", "--help":
		fmt.Fprint(cio.out, "Usage: pastefy admin [-hV] [COMMAND]\nManage local accounts\n"+adminCommands)
		return 0
	case "-V", "--version":
		// No version provider: picocli printed nothing
		return 0
	case "set-password":
		return runSetPassword(l, args[1:], cio)
	}
	if strings.HasPrefix(args[0], "-") {
		fmt.Fprintf(cio.err, "Unknown option: '%s'\n", args[0])
	} else {
		fmt.Fprintf(cio.err, "Unmatched argument at index 1: '%s'\n", args[0])
	}
	fmt.Fprint(cio.err, "Usage: pastefy admin [-hV] [COMMAND]\nManage local accounts\n"+adminCommands)
	return 2
}

// runSetPassword is "pastefy admin set-password [-u|--username NAME] [--stdin]": sets a local account's password,
// creating the admin account if it doesn't exist. The password is never printed or logged.
func runSetPassword(l *Local, args []string, cio adminIO) int {
	var username *string
	stdin := false
	usageError := func(format string, a ...any) int {
		fmt.Fprintf(cio.err, format+"\n", a...)
		fmt.Fprint(cio.err, setPasswordUsage)
		return 2
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			fmt.Fprint(cio.out, setPasswordUsage)
			return 0
		case arg == "-V" || arg == "--version":
			return 0
		case arg == "--stdin":
			stdin = true
		case arg == "-u" || arg == "--username":
			if i+1 >= len(args) {
				return usageError("Missing required parameter for option '--username' (<username>)")
			}
			i++
			v := args[i]
			username = &v
		case strings.HasPrefix(arg, "--username="):
			v := strings.TrimPrefix(arg, "--username=")
			username = &v
		case strings.HasPrefix(arg, "-u") && len(arg) > 2:
			v := strings.TrimPrefix(strings.TrimPrefix(arg, "-u"), "=")
			username = &v
		case strings.HasPrefix(arg, "-"):
			return usageError("Unknown option: '%s'", arg)
		default:
			// picocli counts from the "admin" argument
			return usageError("Unmatched argument at index %d: '%s'", i+2, arg)
		}
	}

	adminName := l.adminName()
	name := adminName
	if username != nil {
		name = NormalizeUsername(*username)
	}
	if !IsValidUsername(name) {
		fmt.Fprintln(cio.err, "Invalid username: "+name)
		return 2
	}

	var password string
	if stdin {
		line, ok := readLine(cio.in)
		if ok {
			password = line
		}
	} else {
		if cio.readPassword == nil {
			fmt.Fprintln(cio.err, "No terminal available. Run with -it (docker exec -it ...) or pass --stdin.")
			return 2
		}
		first, err1 := cio.readPassword(fmt.Sprintf("New password for '%s': ", name))
		second, err2 := cio.readPassword("Repeat the password: ")
		if err1 != nil || err2 != nil || first != second {
			fmt.Fprintln(cio.err, "The passwords don't match. Nothing was changed.")
			return 1
		}
		password = first
	}

	if problem := ValidateNewPassword(password); problem != "" {
		fmt.Fprintln(cio.err, problem+". Nothing was changed.")
		return 1
	}

	user := l.FindLocalUser(name)
	if user == nil {
		if name != adminName {
			fmt.Fprintln(cio.err, "No local account named '"+name+"'.")
			return 1
		}
		var err error
		user, err = l.CreateLocalUser(name, nil, password, store.UserTypeAdmin)
		if err != nil {
			fmt.Fprintf(cio.err, "Could not create the admin account: %v\n", err)
			return 1
		}
		fmt.Fprintln(cio.out, "Created local admin account '"+name+"'.")
	}
	if err := l.SetPassword(user, password, 0); err != nil {
		fmt.Fprintf(cio.err, "Could not set the password: %v\n", err)
		return 1
	}
	fmt.Fprintln(cio.out, "Password set for '"+name+"'. Its other sessions were signed out.")
	return 0
}

// readLine reads the first line like Java's BufferedReader.readLine: the line ends at \n, \r or \r\n, and ok is false
// when the input is empty.
func readLine(r io.Reader) (line string, ok bool) {
	br := bufio.NewReader(r)
	var sb strings.Builder
	for {
		c, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) && sb.Len() > 0 {
				return sb.String(), true
			}
			return sb.String(), sb.Len() > 0
		}
		if c == '\n' || c == '\r' {
			return sb.String(), true
		}
		sb.WriteByte(c)
	}
}
