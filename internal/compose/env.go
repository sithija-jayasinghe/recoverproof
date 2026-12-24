package compose

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ParseEnv reads the drill's variables: NAME=value lines, blank lines and
// comments. Docker and Compose disagree on what quotes, "$" and "#" mean in
// such files, so where they would, the value has to be in single quotes,
// which always means "exactly this".
func ParseEnv(data []byte) (map[string]string, error) {
	env := map[string]string{}
	var errs []error
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || !envName.MatchString(name) {
			errs = append(errs, fmt.Errorf("env_file line %d: want NAME=value", i+1))
			continue
		}
		if _, twice := env[name]; twice {
			errs = append(errs, fmt.Errorf("env_file line %d: %s is set twice", i+1, name))
		}
		// These would steer the docker program itself.
		if name == "PATH" || name == "HOME" || strings.HasPrefix(name, "DOCKER_") || strings.HasPrefix(name, "COMPOSE_") || strings.HasPrefix(name, "LD_") {
			errs = append(errs, fmt.Errorf("env_file line %d: %s cannot be set here", i+1, name))
		}
		v, ok := unquote(value)
		if !ok {
			errs = append(errs, fmt.Errorf(`env_file line %d: put the value of %s in single quotes ('...')`, i+1, name))
		}
		env[name] = v
	}
	return env, errors.Join(errs...)
}

// loader are the variables that change how Linux starts a program.
var loader = map[string]bool{
	"LD_ASSUME_KERNEL": true, "LD_AUDIT": true, "LD_BIND_NOT": true, "LD_BIND_NOW": true, "LD_DEBUG": true,
	"LD_DEBUG_OUTPUT": true, "LD_DYNAMIC_WEAK": true, "LD_HWCAP_MASK": true, "LD_LIBRARY_PATH": true,
	"LD_ORIGIN_PATH": true, "LD_POINTER_GUARD": true, "LD_PREFER_MAP_32BIT_EXEC": true, "LD_PRELOAD": true,
	"LD_PROFILE": true, "LD_PROFILE_OUTPUT": true, "LD_SHOW_AUXV": true, "LD_TRACE_LOADED_OBJECTS": true,
	"LD_TRACE_PRELINKING": true, "LD_USE_LOAD_BIAS": true, "LD_VERBOSE": true, "LD_WARN": true,
}

// steersDocker reports whether a variable could change what the docker
// program on this machine does. An app may have settings with such names, and
// its container gets them, but the docker program never does.
func steersDocker(name string) bool {
	return name == "PATH" || name == "HOME" || loader[name] ||
		strings.HasPrefix(name, "DOCKER_") || strings.HasPrefix(name, "COMPOSE_")
}

// setForDocker are the ones that the docker program has a value of its own
// for, which must not end up in the app.
var setForDocker = map[string]bool{"PATH": true, "HOME": true, "DOCKER_HOST": true, "DOCKER_CONFIG": true}

// forDocker is env without the variables that would steer docker.
func forDocker(env map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		if !steersDocker(k) {
			out[k] = v
		}
	}
	return out
}

func unquote(v string) (string, bool) {
	if n := len(v); n >= 2 && v[0] == '\'' && v[n-1] == '\'' {
		return v[1 : n-1], !strings.Contains(v[1:n-1], "'")
	}
	if n := len(v); n >= 2 && v[0] == '"' && v[n-1] == '"' {
		return v[1 : n-1], !strings.ContainsAny(v[1:n-1], `"\$`)
	}
	return v, !strings.ContainsAny(v, "'\"\\$#\x00")
}

// missing returns the variables that text needs and env does not have.
// Compose would fill in an empty value and carry on.
func missing(text string, env map[string]string) []string {
	var out []string
	for _, r := range references(text) {
		if _, ok := env[r.name]; !ok && !r.optional {
			out = append(out, r.name)
		}
	}
	return out
}

// reference is one use of a variable.
type reference struct {
	name string
	// optional is true when the text says what to do without the variable.
	optional bool
}

// references finds the variables that Compose would fill in.
func references(text string) []reference {
	var out []reference
	for i := 0; i < len(text); i++ {
		if text[i] != '$' || i+1 == len(text) {
			continue
		}
		i++
		if text[i] == '$' { // "$$" is a plain dollar sign.
			continue
		}
		braces := text[i] == '{'
		if braces {
			i++
		}
		start := i
		for i < len(text) && (text[i] == '_' || text[i] >= '0' && text[i] <= '9' || text[i]|0x20 >= 'a' && text[i]|0x20 <= 'z') {
			i++
		}
		name := text[start:i]
		// ${NAME:-default}, ${NAME-default}, ${NAME:+other} and ${NAME+other}
		// say what to do without the variable. ${NAME:?message} does not.
		optional := braces && (strings.HasPrefix(text[i:], ":-") || strings.HasPrefix(text[i:], "-") ||
			strings.HasPrefix(text[i:], ":+") || strings.HasPrefix(text[i:], "+"))
		if name != "" {
			out = append(out, reference{name, optional})
		}
		i--
	}
	return out
}
