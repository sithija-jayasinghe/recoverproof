package compose

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func testdata(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var shopEnv = map[string]string{"SECRET_KEY": "made-up", "TAG": "1.4", "SMTP_HOST": "nowhere"}

func TestReduceKeepsOnlyWhatADrillUses(t *testing.T) {
	r, err := Reduce(testdata(t, "shop.yml"), []string{"web", "worker", "redis"}, shopEnv)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Services map[string]map[string]yaml.Node
	}
	if err := yaml.Unmarshal(r.YAML, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Services) != 3 {
		t.Errorf("got %d services, want 3", len(got.Services))
	}
	for name, svc := range got.Services {
		for field := range svc {
			if !used[field] {
				t.Errorf("service %s: %s reached docker compose", name, field)
			}
		}
	}
	// "admin" is not chosen, and nothing of it may be left.
	for _, gone := range []string{"privileged", "docker.sock", "prod.env", "8080", "&", "*"} {
		if strings.Contains(string(r.YAML), gone) {
			t.Errorf("the smaller file still has %q:\n%s", gone, r.YAML)
		}
	}
	if !slices.Equal(r.UsesEnvFile, []string{"web"}) {
		t.Errorf("UsesEnvFile = %v", r.UsesEnvFile)
	}
}

// Every field that is not on a list is refused, and no field is on two.
func TestFieldListsDoNotOverlap(t *testing.T) {
	for f := range used {
		if leftOut[f] || refused[f] != "" {
			t.Errorf("%s is on two lists", f)
		}
	}
	for f := range leftOut {
		if refused[f] != "" {
			t.Errorf("%s is on two lists", f)
		}
	}
}

func TestReduceRefuses(t *testing.T) {
	// one is a file with one service that has the given extra lines.
	one := func(extra string) string {
		return "services:\n  web:\n    image: app:1\n" + extra
	}
	type test struct{ name, file, want string }
	tests := []test{
		{"unknown field", one("    teleport: here\n"), "teleport: not supported"},
		{"privileged by variable", one("    privileged: ${P:-true}\n"), "full control of this machine"},
		{"merged in from elsewhere", "x-base: &b {privileged: true}\nservices:\n  web:\n    <<: *b\n    image: app:1\n", "full control of this machine"},
		{"merged in from a list", "x-a: &a {tty: true}\nx-b: &b {pid: host}\nservices:\n  web:\n    <<: [*a, *b]\n    image: app:1\n", "this machine's processes"},
		{"whole service is an alias", "x-w: &w {image: app:1, devices: [/dev/sda]}\nservices:\n  web: *w\n", "machine's devices"},
		{"no image", "services:\n  web:\n    build: .\n", "image: required"},
		{"network alias", one("    networks: {back: {aliases: [db]}}\n"), "networks.back"},
		{"dependency not chosen", one("    depends_on: [db]\n"), "needs db, which is not in app.services"},
		{"dependency not chosen, long form", one("    depends_on: {db: {condition: service_healthy}}\n"), "needs db"},
		{"variable missing", one("    command: run ${TOKEN}\n"), "variable TOKEN"},
		{"variable missing, no braces", one("    command: run $TOKEN now\n"), "variable TOKEN"},
		{"variable missing, with a message", one("    command: run ${TOKEN:?set me}\n"), "variable TOKEN"},
		{"variable missing in a default", one("    command: run ${A:-${TOKEN}}\n"), "variable TOKEN"},
		{"variable passed on, list", one("    environment: [TOKEN]\n"), "variable TOKEN"},
		{"variable passed on, map", one("    environment: {TOKEN: }\n"), "variable TOKEN"},
		{"no such service", "services: {db: {image: x}}\n", "no service web"},
		{"service from an include", "include: [other.yml]\nservices: {db: {image: x}}\n", "include are not read"},
		{"no services", "volumes: {}\n", "has no services"},
		{"not YAML", "services: [\n", "not valid YAML"},
		{"empty file", "", "not valid YAML"},
		{"two documents", one("") + "---\nservices: {web: {privileged: true}}\n", "single YAML document"},
		{"set twice", one("    image: other:1\n"), "sets image twice"},
		{"alias bomb", "a: &a [x,x,x,x,x,x,x,x,x,x]\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a,*a]\nc: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b,*b]\nd: &d [*c,*c,*c,*c,*c,*c,*c,*c,*c,*c]\ne: [*d,*d,*d,*d,*d,*d,*d,*d,*d,*d]\nservices: {}\n", "too large"},
	}
	for field := range refused {
		tests = append(tests, test{"field " + field, one("    " + field + ": [x]\n"), field + ": " + refused[field]})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Reduce([]byte(tt.file), []string{"web"}, nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
		})
	}

	_, err := Reduce([]byte(one("    pid: host\n    devices: [/dev/sda]\n    command: $A $B\n")), []string{"web", "web", "db"}, nil)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{"pid", "devices", "variable A", "variable B", "listed twice", "no service db"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("all problems should be listed at once; %q is missing from:\n%v", want, err)
		}
	}
}

func TestReduceAllows(t *testing.T) {
	for name, extra := range map[string]string{
		"switched off":            "    privileged: false\n    cap_add: []\n    dns:\n    pid: \"\"\n",
		"default for a variable":  "    command: run ${A:-x} ${B-y} ${C:+z} ${D+w}\n",
		"plain dollar signs":      "    command: echo $$HOME $$ 5$\n",
		"plain networks":          "    networks: [front, back]\n",
		"networks as a map":       "    networks: {front: , back: {}}\n",
		"own fields for tools":    "    x-note: {privileged: true}\n",
		"ports, limits and such":  "    ports: [\"80:80\"]\n    mem_limit: 1g\n    restart: always\n    deploy: {replicas: 3}\n",
		"variables in left-outs":  "    ports: [\"${PORT}:80\"]\n    labels: {a: $NOPE}\n",
		"a field that wins merge": "    <<: {tty: true, image: other}\n",
	} {
		if _, err := Reduce([]byte("services:\n  web:\n    image: app:1\n"+extra), []string{"web"}, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The docker program has its own meaning for some names. It is not told about
// the drill's value, so a file that needs it there cannot be read right.
func TestReduceVariablesOfDocker(t *testing.T) {
	env := map[string]string{"DOCKER_HOST": "s3cr3t", "DOCKER_TAG": "s3cr3t", "HOME": "s3cr3t", "LD_PRELOAD": "s3cr3t", "LD_CONTAINER_NAME": "links"}
	for extra, want := range map[string]string{
		"    command: run ${DOCKER_TAG}\n":           "variable DOCKER_TAG, which",
		"    command: run ${DOCKER_TAG:-1}\n":        "variable DOCKER_TAG, which",
		"    command: run $LD_PRELOAD\n":             "variable LD_PRELOAD, which",
		"    environment: [HOME]\n":                  "variable HOME, which",
		"    command: run ${DOCKER_CONFIG:-x}\n":     "variable DOCKER_CONFIG, which",
		"    command: run ${COMPOSE_X:-1}\n":         "",
		"    environment: [DOCKER_TAG]\n":            "",
		"    container_name: ${LD_CONTAINER_NAME}\n": "",
	} {
		_, err := Reduce([]byte("services:\n  web:\n    image: app:1\n"+extra), []string{"web"}, env)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: got %v, want %q", extra, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("%q: the error shows the value", extra)
		}
	}
}

func TestReduceErrorsDoNotShowValues(t *testing.T) {
	file := `services:
  web:
    image: app:1
    environment: {PASSWORD: s3cr3t-value, MISSING: }
    extra_hosts: ["s3cr3t-value:10.0.0.1"]
    command: run --token s3cr3t-value $MISSING
`
	_, err := Reduce([]byte(file), []string{"web"}, map[string]string{"X": "s3cr3t-value"})
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("got %v, want an error without the value", err)
	}
}

func TestParseEnv(t *testing.T) {
	env, err := ParseEnv([]byte("# drill values\n\nA=1\nexport B = two words \nC='it is $5 #1 \\n'\nD=\"quoted\"\nE=\nF=a=b\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "1", "B": "two words", "C": `it is $5 #1 \n`, "D": "quoted", "E": "", "F": "a=b"}
	if fmt.Sprint(env) != fmt.Sprint(want) {
		t.Errorf("got %q, want %q", env, want)
	}
	// An app may call its settings what it likes; docker is not told of these.
	for _, name := range []string{"LD_SUPERUSER_NAME", "LD_PRELOAD", "DOCKER_HOST", "COMPOSE_FILE", "PATH", "HOME"} {
		if env, err := ParseEnv([]byte(name + "=x")); err != nil || env[name] != "x" {
			t.Errorf("%s: got %q, %v", name, env, err)
		}
	}
	for _, line := range []string{"no equals sign", "=x", "1A=x", "A B=x", "A=pa$$word", "A=x # note", `A="a\nb"`, `A="$B"`, "A='it's'", "A=\"x", "A=1\nA=2"} {
		if _, err := ParseEnv([]byte(line)); err == nil {
			t.Errorf("%q: want an error", line)
		}
	}
	if _, err := ParseEnv([]byte("TOKEN=s3cr3t$x")); err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("got %v, want an error without the value", err)
	}
}

// Whatever the file, Reduce must not crash, and nothing outside the list of
// used fields may get through.
func FuzzReduce(f *testing.F) {
	f.Add(testdata(f, "shop.yml"))
	f.Add([]byte("x: &x {pid: host}\nservices:\n  web:\n    <<: *x\n    image: a\n"))
	f.Add([]byte("services: {web: {image: '${A}', privileged: true}}\n---\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := Reduce(data, []string{"web"}, shopEnv)
		if err != nil {
			return
		}
		var got struct {
			Services map[string]map[string]yaml.Node
		}
		if err := yaml.Unmarshal(r.YAML, &got); err != nil {
			t.Fatalf("the smaller file is not valid: %v\n%s", err, r.YAML)
		}
		for name, svc := range got.Services {
			for field := range svc {
				if name != "web" || !used[field] {
					t.Fatalf("%s.%s got through", name, field)
				}
			}
		}
	})
}
