package ssh

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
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
		key, arguments := configLine(scanner.Text())
		switch key {
		case "":
			continue
		case "host":
			inBlock = hostMatches(arguments, alias)
			continue
		case "match":
			inBlock = false
			continue
		}
		if !inBlock || len(arguments) == 0 {
			continue
		}
		value := arguments[0]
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
		IdentitiesOnly: isYes(values["identitiesonly"]),
		AliveInterval:  configTime(values["serveraliveinterval"]),
		AliveCount:     defaultAliveCount,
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

// isYes reports whether a flag is set, which ssh takes either word for.
func isYes(value string) bool {
	return strings.EqualFold(value, "yes") || strings.EqualFold(value, "true")
}

// configTime reads a time as ssh writes them: numbers with a unit each, s, m, h, d or w, which are added up, a number
// without one being seconds. What is not such a time is none at all.
func configTime(value string) time.Duration {
	var total time.Duration
	for value != "" {
		end := strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' })
		unit := time.Second
		digits := value
		if end >= 0 {
			digits = value[:end]
			switch value[end] {
			case 's', 'S':
			case 'm', 'M':
				unit = time.Minute
			case 'h', 'H':
				unit = time.Hour
			case 'd', 'D':
				unit = 24 * time.Hour
			case 'w', 'W':
				unit = 7 * 24 * time.Hour
			default:
				return 0
			}
			value = value[end+1:]
		} else {
			value = ""
		}
		count, err := strconv.ParseInt(digits, 10, 64)
		if err != nil || count > int64((math.MaxInt64-total)/unit) {
			return 0
		}
		total += time.Duration(count) * unit
	}
	return total
}

// configLine splits a line into its keyword, in lower case, and its arguments, which whitespace, an equals sign or both
// separate. A blank line or a comment has no keyword.
func configLine(line string) (string, []string) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", nil
	}
	end := strings.IndexAny(line, " \t=")
	if end < 0 {
		return strings.ToLower(line), nil
	}
	value := strings.TrimLeft(line[end:], " \t")
	if rest, ok := strings.CutPrefix(value, "="); ok {
		value = rest
	}
	return strings.ToLower(line[:end]), configArguments(value)
}

// configArguments splits a value into its words as ssh does. Quotes, single or double, hold a word together and are left
// out of it, a backslash takes a quote, a backslash or, outside quotes, a space as it is, and a # where a word would begin
// starts a comment.
func configArguments(value string) []string {
	var arguments []string
	var word strings.Builder
	inWord := false
	var quote byte
	for at := 0; at < len(value); at++ {
		char := value[at]
		switch {
		case char == '\\' && at+1 < len(value) && (strings.IndexByte(`"'\`, value[at+1]) >= 0 || quote == 0 && value[at+1] == ' '):
			at++
			word.WriteByte(value[at])
			inWord = true
		case quote != 0 && char == quote:
			quote = 0
		case quote != 0:
			word.WriteByte(char)
		case char == '"' || char == '\'':
			quote = char
			inWord = true
		case char == ' ' || char == '\t':
			if inWord {
				arguments = append(arguments, word.String())
				word.Reset()
				inWord = false
			}
		case char == '#' && !inWord:
			return arguments
		default:
			word.WriteByte(char)
			inWord = true
		}
	}
	if inWord {
		arguments = append(arguments, word.String())
	}
	return arguments
}

// hostMatches reports whether a Host line's patterns match an alias, whatever the case.
func hostMatches(patterns []string, alias string) bool {
	alias = strings.ToLower(alias)
	matched := false
	for _, pattern := range patterns {
		pattern, negated := strings.CutPrefix(strings.ToLower(pattern), "!")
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
