package compose

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// used are the service fields a drill acts on. They are the only ones that
// reach docker compose.
var used = map[string]bool{
	"command": true, "container_name": true, "depends_on": true, "entrypoint": true,
	"environment": true, "healthcheck": true, "image": true, "init": true,
	"read_only": true, "tmpfs": true, "user": true, "volumes": true, "working_dir": true,
}

// leftOut are the fields a drill can do without, or replaces with its own.
var leftOut = map[string]bool{
	// The drill has its own network, limits, logs, labels and life span.
	"annotations": true, "cpu_count": true, "cpu_percent": true, "cpu_shares": true, "cpus": true,
	"cpuset": true, "deploy": true, "expose": true, "labels": true, "logging": true,
	"mem_limit": true, "mem_reservation": true, "mem_swappiness": true, "memswap_limit": true,
	"pids_limit": true, "ports": true, "restart": true, "scale": true,
	"stop_grace_period": true, "stop_signal": true,
	// How the app is built, fetched and developed, not how it runs.
	"build": true, "develop": true, "platform": true, "pull_policy": true,
	// Only useful with a person at the keyboard, or to pick services.
	// Other services do not see a hostname.
	"hostname": true, "attach": true, "profiles": true, "stdin_open": true, "tty": true,
	// A drill's containers are at least this restricted already, or run
	// without the extra restriction.
	"cap_drop": true, "oom_kill_disable": true, "oom_score_adj": true,
	// Read separately: see env_file and networks in Reduce.
	"env_file": true, "networks": true,
}

// refused explains the fields that people do use, and a drill must not.
var refused = map[string]string{
	"cap_add":             "gives the app extra rights on this machine",
	"configs":             "configs are not supported yet",
	"device_cgroup_rules": "gives the app access to this machine's devices",
	"devices":             "gives the app access to this machine's devices",
	"dns":                 "a drill has no way out to a DNS server",
	"extends":             "takes settings from another file or service; write them out in this one",
	"external_links":      "connects the app to containers outside the drill",
	"extra_hosts":         "points the app at other machines",
	"gpus":                "gives the app access to this machine's devices",
	"ipc":                 "can share memory with this machine",
	"links":               "links are not supported; services reach each other by name",
	"network_mode":        "can put the app on this machine's network",
	"pid":                 "can show the app this machine's processes",
	"post_start":          "hooks are not supported",
	"pre_stop":            "hooks are not supported",
	"privileged":          "gives the app full control of this machine",
	"secrets":             "secrets are not supported yet; use app.env_file with made-up values",
	"security_opt":        "can switch off protections",
	"sysctls":             "changes system settings",
	"userns_mode":         "can switch off protections",
	"volumes_from":        "shares another container's data",
}

// Reduced is the part of a Compose file that a drill needs.
type Reduced struct {
	// YAML is the smaller file, for docker compose config.
	YAML []byte
	// UsesEnvFile lists the services with an env_file. They get the drill's
	// variables instead.
	UsesEnvFile []string
}

// maxNodes stops a small file whose aliases expand into a huge one.
const maxNodes = 50_000

// Reduce checks a Compose file and cuts it down to the chosen services. env
// holds the drill's variables. Every problem is reported, not only the first.
func Reduce(data []byte, services []string, env map[string]string) (*Reduced, error) {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil || doc.Kind != yaml.DocumentNode {
		// The YAML error can quote the file.
		return nil, errors.New("the Compose file is not valid YAML")
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New(`the Compose file must be a single YAML document, without "---" in the middle`)
	}
	budget := maxNodes
	root, err := expand(doc.Content[0], &budget)
	if err != nil {
		return nil, err
	}
	all := get(root, "services")
	if all == nil || all.Kind != yaml.MappingNode {
		return nil, errors.New("the Compose file has no services")
	}
	if len(services) == 0 {
		return nil, errors.New("no services were chosen")
	}

	var errs []error
	out := &Reduced{}
	kept := mapping()
	volumes := mapping()
	for i, name := range services {
		if slices.Contains(services[:i], name) {
			errs = append(errs, fmt.Errorf("service %s is listed twice", clip(name)))
			continue
		}
		svc := get(all, name)
		if svc == nil {
			why := ""
			if get(root, "include") != nil {
				why = " (files pulled in with include are not read)"
			}
			errs = append(errs, fmt.Errorf("the Compose file has no service %s%s", clip(name), why))
			continue
		}
		if svc.Kind != yaml.MappingNode {
			errs = append(errs, fmt.Errorf("service %s is not a list of settings", name))
			continue
		}
		small, problems := reduceService(svc, services, env)
		for _, p := range problems {
			errs = append(errs, fmt.Errorf("service %s: %s", name, p))
		}
		set(kept, name, small)
		if !empty(get(svc, "env_file")) {
			out.UsesEnvFile = append(out.UsesEnvFile, name)
		}
	}
	// Only the names: a drill never uses the volumes themselves.
	if v := get(root, "volumes"); v != nil && v.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(v.Content); i += 2 {
			set(volumes, v.Content[i].Value, mapping())
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	file := mapping()
	set(file, "services", kept)
	set(file, "volumes", volumes)
	out.YAML, err = yaml.Marshal(file)
	return out, err
}

func reduceService(svc *yaml.Node, chosen []string, env map[string]string) (*yaml.Node, []string) {
	small := mapping()
	var problems []string
	for i := 0; i+1 < len(svc.Content); i += 2 {
		key, value := svc.Content[i].Value, svc.Content[i+1]
		switch {
		case empty(value):
			// Not set, or switched off, such as "privileged: false". An
			// empty command or entrypoint does mean something.
			if (key == "command" || key == "entrypoint") && value.Tag != "!!null" {
				set(small, key, value)
			}
		case used[key]:
			set(small, key, value)
		case leftOut[key], strings.HasPrefix(key, "x-"):
		case refused[key] != "":
			problems = append(problems, fmt.Sprintf("%s: %s", key, refused[key]))
		default:
			problems = append(problems, fmt.Sprintf("%s: not supported in a drill", clip(key)))
		}
	}
	if get(small, "image") == nil {
		problems = append(problems, "image: required; a drill runs a ready-made image and does not build one")
	}
	if n := get(svc, "networks"); n != nil && n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !empty(n.Content[i+1]) {
				problems = append(problems, fmt.Sprintf("networks.%s: aliases and fixed addresses are not supported", clip(n.Content[i].Value)))
			}
		}
	}
	for _, dep := range dependencies(get(small, "depends_on")) {
		if !slices.Contains(chosen, dep) {
			problems = append(problems, fmt.Sprintf("depends_on: needs %s, which is not in app.services", clip(dep)))
		}
	}

	need, steers := map[string]bool{}, map[string]bool{}
	scalars(small, func(text string) {
		for _, name := range missing(text, env) {
			need[name] = true
		}
		for _, r := range references(text) {
			if _, set := env[r.name]; set && steersDocker(r.name) || setForDocker[r.name] {
				steers[r.name] = true
			}
		}
	})
	for _, name := range passedOn(get(small, "environment")) {
		if _, ok := env[name]; !ok {
			need[name] = true
		} else if setForDocker[name] {
			steers[name] = true
		}
	}
	for _, name := range sortedKeys(steers) {
		if !need[name] {
			problems = append(problems, fmt.Sprintf("uses the variable %s, which docker compose has its own meaning for; write the value out, or use another name", clip(name)))
		}
	}
	names := make([]string, 0, len(need))
	for name := range need {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		problems = append(problems, fmt.Sprintf("needs the variable %s, which is not in app.env_file", clip(name)))
	}
	return small, problems
}

// dependencies lists the services in a depends_on, in either form.
func dependencies(n *yaml.Node) []string {
	var out []string
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.SequenceNode:
		for _, c := range n.Content {
			out = append(out, c.Value)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			out = append(out, n.Content[i].Value)
		}
	}
	return out
}

// passedOn lists the variables that an environment names without a value:
// Compose would take them from the shell.
func passedOn(n *yaml.Node) []string {
	var out []string
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if c.Kind == yaml.ScalarNode && !strings.Contains(c.Value, "=") {
				out = append(out, c.Value)
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if v := n.Content[i+1]; v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
				out = append(out, n.Content[i].Value)
			}
		}
	}
	return out
}

// expand returns a copy of n with aliases and "<<" merges written out, so
// that nothing about a service is defined somewhere else.
func expand(n *yaml.Node, budget *int) (*yaml.Node, error) {
	if *budget--; *budget < 0 {
		return nil, errors.New("the Compose file is too large")
	}
	if n.Kind == yaml.AliasNode {
		return expand(n.Alias, budget)
	}
	c := &yaml.Node{Kind: n.Kind, Tag: n.Tag, Value: n.Value, Style: n.Style}
	if n.Kind != yaml.MappingNode {
		for _, child := range n.Content {
			e, err := expand(child, budget)
			if err != nil {
				return nil, err
			}
			c.Content = append(c.Content, e)
		}
		return c, nil
	}
	var merges []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, err := expand(n.Content[i], budget)
		if err != nil {
			return nil, err
		}
		v, err := expand(n.Content[i+1], budget)
		if err != nil {
			return nil, err
		}
		switch {
		case k.Tag == "!!merge" && v.Kind == yaml.SequenceNode:
			merges = append(merges, v.Content...)
		case k.Tag == "!!merge":
			merges = append(merges, v)
		case k.Kind != yaml.ScalarNode:
			return nil, errors.New("the Compose file has a name that is not text")
		case get(c, k.Value) != nil:
			return nil, fmt.Errorf("the Compose file sets %s twice in the same place", clip(k.Value))
		default:
			c.Content = append(c.Content, k, v)
		}
	}
	// A field of its own wins over a merged one, and an earlier merge over a
	// later one.
	for _, m := range merges {
		if m.Kind != yaml.MappingNode {
			return nil, errors.New(`the Compose file has a "<<" that does not merge settings`)
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			if get(c, m.Content[i].Value) == nil {
				c.Content = append(c.Content, m.Content[i], m.Content[i+1])
			}
		}
	}
	return c, nil
}

func mapping() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func get(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func set(m *yaml.Node, key string, value *yaml.Node) {
	k := &yaml.Node{}
	k.SetString(key)
	m.Content = append(m.Content, k, value)
}

// empty reports whether a setting is absent, null, false or has nothing in it.
func empty(n *yaml.Node) bool {
	if n == nil {
		return true
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Value == "" || n.Tag == "!!null" || n.Tag == "!!bool" && strings.EqualFold(n.Value, "false")
	default:
		return len(n.Content) == 0
	}
}

func scalars(n *yaml.Node, f func(string)) {
	if n.Kind == yaml.ScalarNode {
		f(n.Value)
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			continue // Compose does not replace variables in names.
		}
		scalars(c, f)
	}
}

// clip keeps a name from the file short and on one line.
func clip(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}
