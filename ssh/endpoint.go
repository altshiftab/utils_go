package ssh

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
)

const (
	defaultPort = "22"
	// defaultAliveCount is ssh's ServerAliveCountMax where the config gives none.
	defaultAliveCount = 3
)

// Endpoint is where an sshd is and who to be there, as an ssh config gives them for an alias.
type Endpoint struct {
	// Address is a host and a port.
	Address string
	User    string
	// IdentityFiles name the keys to offer first, those ssh has by default where there are none. With IdentitiesOnly, the
	// agent's others are not offered.
	IdentityFiles  []string
	IdentitiesOnly bool
	// AliveInterval is how often the host is asked whether it is still there, and never where it is zero. The connection
	// is ended once one question has gone unanswered for AliveCount intervals.
	AliveInterval time.Duration
	AliveCount    int
}

// LoadEndpoint resolves an alias by the user's own ssh config, ~/.ssh/config. A missing one gives ssh's defaults.
func LoadEndpoint(alias string) (*Endpoint, error) {
	path, err := inSshDirectory("config")
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path) //nolint:gosec // The user's own config.
	if errors.Is(err, fs.ErrNotExist) {
		return ResolveEndpoint(strings.NewReader(""), alias)
	}
	if err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("os open: %w", err), path)
	}
	defer func() { _ = file.Close() }()
	return ResolveEndpoint(file, alias)
}

// ResolveEndpoint reads an ssh config for an alias as ssh does. HostName, Port, User, IdentitiesOnly, ServerAliveInterval
// and ServerAliveCountMax each take the first value a matching Host block gives, and IdentityFile takes all of them.
//
// A block matches when one of its patterns does and none of those negated with !. Match blocks are passed over, Include is
// not followed, and no % token is expanded. Nor is anything else read, such as ProxyJump, HostKeyAlias or IdentityAgent.
func ResolveEndpoint(config io.Reader, alias string) (*Endpoint, error) {
	if alias == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("alias"))
	}
	values := make(map[string]string)
	var identityFiles []string
	// What comes before the first Host is for every host.
	inBlock := true
	scanner := bufio.NewScanner(config)
	for scanner.Scan() {
		key, value := configLine(scanner.Text())
		switch key {
		case "":
			continue
		case "host":
			inBlock = hostMatches(value, alias)
			continue
		case "match":
			inBlock = false
			continue
		}
		if !inBlock {
			continue
		}
		if key == "identityfile" {
			identityFiles = append(identityFiles, value)
			continue
		}
		if _, set := values[key]; !set {
			values[key] = value
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, altshiftErrors.NewWithTrace(fmt.Errorf("scan ssh config: %w", err), alias)
	}

	endpoint := &Endpoint{
		Address:        net.JoinHostPort(cmp.Or(values["hostname"], alias), cmp.Or(values["port"], defaultPort)),
		User:           cmp.Or(values["user"], userName()),
		IdentityFiles:  identityFiles,
		IdentitiesOnly: strings.EqualFold(values["identitiesonly"], "yes"),
		AliveCount:     defaultAliveCount,
	}
	if seconds, err := strconv.Atoi(values["serveraliveinterval"]); err == nil && seconds > 0 {
		endpoint.AliveInterval = time.Duration(seconds) * time.Second
	}
	if count, err := strconv.Atoi(values["serveralivecountmax"]); err == nil && count > 0 {
		endpoint.AliveCount = count
	}
	return endpoint, nil
}

// userName is that of the user running this, or empty if there is no telling.
func userName() string {
	if name := os.Getenv("USER"); name != "" {
		return name
	}
	current, err := user.Current()
	if err != nil || current == nil {
		return ""
	}
	return current.Username
}

// inSshDirectory is the path of a file in the user's ~/.ssh.
func inSshDirectory(name string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", altshiftErrors.NewWithTrace(fmt.Errorf("os user home dir: %w", err))
	}
	return filepath.Join(home, ".ssh", name), nil
}

// configLine splits a line into its keyword, in lower case, and its value, which whitespace, an equals sign or both
// separate. A blank line or a comment has no keyword.
func configLine(line string) (string, string) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", ""
	}
	end := strings.IndexAny(line, " \t=")
	if end < 0 {
		return strings.ToLower(line), ""
	}
	value := strings.TrimLeft(line[end:], " \t")
	if rest, ok := strings.CutPrefix(value, "="); ok {
		value = strings.TrimLeft(rest, " \t")
	}
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		value = value[1 : len(value)-1]
	}
	return strings.ToLower(line[:end]), value
}

// hostMatches reports whether a Host line's patterns match an alias, whatever the case.
func hostMatches(patterns string, alias string) bool {
	alias = strings.ToLower(alias)
	matched := false
	for pattern := range strings.FieldsSeq(strings.ToLower(patterns)) {
		pattern, negated := strings.CutPrefix(strings.ReplaceAll(pattern, `"`, ""), "!")
		if !wildcardMatch(pattern, alias) {
			continue
		}
		if negated {
			return false
		}
		matched = true
	}
	return matched
}

// wildcardMatch matches a name against a pattern in which * stands for any run of characters and ? for any one.
func wildcardMatch(pattern string, name string) bool {
	star, resume := -1, 0
	at, from := 0, 0
	for from < len(name) {
		switch {
		case at < len(pattern) && pattern[at] == '*':
			star, resume = at, from
			at++
		case at < len(pattern) && (pattern[at] == '?' || pattern[at] == name[from]):
			at++
			from++
		case star >= 0:
			resume++
			at, from = star+1, resume
		default:
			return false
		}
	}
	for at < len(pattern) && pattern[at] == '*' {
		at++
	}
	return at == len(pattern)
}
