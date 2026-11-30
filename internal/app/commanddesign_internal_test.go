// Copyright (c) 2026, WSO2 LLC. (https://www.wso2.com).
//
// WSO2 LLC. licenses this file to you under the Apache License,
// Version 2.0 (the "License"); you may not use this file except
// in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package app

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/wso2/wso2-cli/sdk/commandtree"
	"github.com/wso2/wso2-cli/sdk/module"
)

// The verbs rule 3 of docs/guides/command-design.md accepts as a command's
// action: the guide's own table, its product operations, and the verbs the
// tree already uses for an operation of their own. A new verb is added here
// in the same change as the command, so a reviewer sees it.
var actionVerbs = []string{
	"list", "show", "create", "update", "delete",
	"deploy", "invoke", "publish", "status",
	"apply", "call", "export", "install", "login", "logout", "promote",
	"redeploy", "rename", "run", "stop", "use",
}

// rejectedVerbs are the spellings rule 3 names as not to use, each with the
// verb that replaces it.
var rejectedVerbs = map[string]string{
	"ls": "list", "get-all": "list",
	"get": "show", "describe": "show", "view": "show",
	"add": "create", "new": "create",
	"edit": "update", "set": "update",
	"remove": "delete", "rm": "delete",
}

// descriptionVerbs are the imperative first words rule 10 accepts. A first
// word ending in "s" passes without being listed, the guide's own "Lists the
// APIs of one project." form.
var descriptionVerbs = []string{
	"add", "apply", "bring", "change", "check", "create", "delete", "deploy",
	"end", "generate", "install", "invoke", "list", "log", "manage", "open",
	"print", "promote", "publish", "read", "record", "remove", "rename",
	"report", "restart", "see", "select", "set", "show", "start", "stop",
	"take", "update", "work",
}

// secretWords mark a flag that rule 6 forbids from taking a value. A flag
// whose name ends in "-variable" names an environment variable instead.
var secretWords = []string{"password", "secret", "token", "key"}

// flagSynonyms are names for one choice; rule 5 lets the command surface use
// one name from each group.
var flagSynonyms = [][]string{
	{"file", "filename", "spec"},
	{"project", "project-id", "proj"},
	{"environment", "env"},
	{"organization", "org", "org-id"},
	{"yes", "force", "assume-yes"},
}

// predatesTheGuide are the findings for commands that shipped before
// docs/guides/command-design.md. The guide keeps existing names stable, so
// these stay until a migration renames them; anything new fails. An entry
// that stops matching a finding fails too, so the list only shrinks.
var predatesTheGuide = map[string]bool{
	// Cobra generates these, named after the shell they complete.
	"rule 3: wso2 completion bash":       true,
	"rule 3: wso2 completion fish":       true,
	"rule 3: wso2 completion powershell": true,
	"rule 3: wso2 completion zsh":        true,

	"rule 3: wso2 config get":             true,
	"rule 3: wso2 config set":             true,
	"rule 3: wso2 config unset":           true,
	"rule 3: wso2 context current":        true,
	"rule 3: wso2 context edit":           true,
	"rule 3: wso2 context product add":    true,
	"rule 3: wso2 context product remove": true,
	"rule 3: wso2 doctor":                 true,
	"rule 3: wso2 help":                   true,
	"rule 3: wso2 org current":            true,
	"rule 3: wso2 product remove":         true,
	"rule 3: wso2 version":                true,
	"rule 3: wso2 whoami":                 true,

	// context create --use selects the new context; context apply --use
	// names the one to select.
	"rule 5: --use": true,

	"rule 3: wso2 example whoami":              true,
	"rule 3: wso2 intg integration build logs": true,
	"rule 3: wso2 intg integration logs":       true,
}

var designedFlagName = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// designedCommand is one visible command, shell or product, as the rules
// read it.
type designedCommand struct {
	namespace string
	path      []string
	short     string
	leaf      bool
	flags     []commandtree.Flag
}

func (c designedCommand) name() string {
	words := []string{"wso2"}
	if c.namespace != "" {
		words = append(words, c.namespace)
	}
	return strings.Join(append(words, c.path...), " ")
}

func (c designedCommand) action() string {
	return c.path[len(c.path)-1]
}

// designSurface is everything the rules read: every visible command, and what
// the shell reserves.
type designSurface struct {
	commands           []designedCommand
	namespaces         []string
	shellNames         map[string]bool
	reservedNames      map[string]bool
	reservedShorthands map[string]bool
}

func shellSurface() designSurface {
	root := Shell{}.rootCommand()
	surface := designSurface{commands: shellCommands(root), shellNames: map[string]bool{}}
	surface.reservedNames, surface.reservedShorthands = reservedShellFlags(root)
	for _, child := range root.Commands() {
		surface.shellNames[child.Name()] = true
	}
	return surface
}

func (s *designSurface) addModule(namespace string, tree commandtree.Tree) {
	s.namespaces = append(s.namespaces, namespace)
	for _, command := range tree.Commands {
		if command.Hidden {
			continue
		}
		s.commands = append(s.commands, designedCommand{
			namespace: namespace, path: command.Path, short: command.Short,
			leaf: !tree.HasChildren(command.Path), flags: command.Flags,
		})
	}
}

// TestEveryCommandFollowsTheCommandDesignGuide checks the rules of
// docs/guides/command-design.md that a program can decide, over the shell's
// tree and the tree every module under modules/ declares. Singular nouns,
// returned data, typed errors and ownership stay with review.
func TestEveryCommandFollowsTheCommandDesignGuide(t *testing.T) {
	surface := shellSurface()
	for namespace, tree := range moduleTrees(t) {
		surface.addModule(namespace, tree)
	}
	findings := surface.findings()

	keys := make([]string, 0, len(findings))
	for key := range findings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !predatesTheGuide[key] {
			t.Errorf("%s (docs/guides/command-design.md)", findings[key])
		}
	}
	for key := range predatesTheGuide {
		if _, found := findings[key]; !found {
			t.Errorf("predatesTheGuide lists %q, which no longer breaks the guide; remove it", key)
		}
	}
}

func TestTheCommandDesignCheckCatchesEachRule(t *testing.T) {
	flag := func(name string, takesValue bool) commandtree.Flag {
		declared := commandtree.Flag{Name: name, Type: "string"}
		if !takesValue {
			declared.Type, declared.NoOptDefault = commandtree.TypeBool, "true"
		}
		return declared
	}
	surface := shellSurface()
	surface.commands = nil
	surface.addModule("login", commandtree.New([]commandtree.Command{
		{Path: []string{"status"}, Short: "Reports the product's state.", Runnable: true},
	}))
	surface.addModule("acme", commandtree.New([]commandtree.Command{
		{Short: "Acme product"},
		{Path: []string{"widget"}, Short: "Work with widgets."},
		{Path: []string{"widget", "get"}, Short: "Shows one widget.", Runnable: true},
		{Path: []string{"widget", "fetch"}, Short: "Fetches widgets.", Runnable: true},
		{Path: []string{"widget", "delete"}, Short: "Deletes a widget.", Runnable: true,
			Flags: []commandtree.Flag{flag("force", false)}},
		{Path: []string{"widget", "list"}, Short: "Widget listing command", Runnable: true,
			Flags: []commandtree.Flag{flag("projectId", true), flag("output", true), flag("api-key", true),
				flag("client-secret-variable", true), flag("project", false), flag("help", false)}},
		{Path: []string{"widget", "update"}, Short: "Updates a widget.", Runnable: true,
			Flags: []commandtree.Flag{flag("project", true), flag("yes", false)}},
		{Path: []string{"acme-gadget", "list"}, Short: "Lists gadgets.", Runnable: true},
	}))

	findings := surface.findings()
	for _, want := range []string{
		"shape: wso2 login",
		"rule 3: wso2 acme widget get",
		"rule 3: wso2 acme widget fetch",
		"rule 4: wso2 acme acme-gadget list",
		"rule 5: wso2 acme widget list --projectId",
		"rule 5: wso2 acme widget list --output",
		"rule 5: --project",
		"rule 5: --yes",
		"rule 6: wso2 acme widget list --api-key",
		"rule 7: wso2 acme widget delete",
		"rule 10: wso2 acme widget list",
	} {
		if _, found := findings[want]; !found {
			t.Errorf("no finding %q", want)
		}
		delete(findings, want)
	}
	for key, message := range findings {
		t.Errorf("unexpected finding %q: %s", key, message)
	}
}

// findings reports each break of a rule, keyed the way predatesTheGuide lists
// it.
func (s designSurface) findings() map[string]string {
	findings := map[string]string{}
	add := func(key, message string) { findings[key] = message }

	for _, namespace := range s.namespaces {
		if s.shellNames[namespace] {
			add("shape: wso2 "+namespace, fmt.Sprintf("wso2 %s: a product namespace is never a shell command name", namespace))
		}
	}
	for _, command := range s.commands {
		name := command.name()
		if command.leaf && len(command.path) > 0 {
			action := command.action()
			if replacement, rejected := rejectedVerbs[action]; rejected {
				add("rule 3: "+name, fmt.Sprintf("%s: the action %q is not used; use %q", name, action, replacement))
			} else if !slices.Contains(actionVerbs, action) {
				add("rule 3: "+name, fmt.Sprintf("%s: the action %q is not in the verb table; add it to actionVerbs if it names a distinct operation", name, action))
			}
			if (action == "delete" || action == "remove") &&
				!slices.ContainsFunc(command.flags, func(f commandtree.Flag) bool { return f.Name == "yes" && !f.TakesValue() }) {
				add("rule 7: "+name, name+": a destructive command declares --yes")
			}
		}
		if command.namespace != "" {
			for _, noun := range command.path {
				if noun == command.namespace || slices.Contains(strings.Split(noun, "-"), command.namespace) {
					add("rule 4: "+name, fmt.Sprintf("%s: %q repeats the namespace", name, noun))
				}
			}
		}
		// A namespace's root describes the product, as its title does, rather
		// than an action.
		if len(command.path) > 0 && !startsWithVerb(command.short) {
			add("rule 10: "+name, fmt.Sprintf("%s: the description %q does not start with a verb", name, command.short))
		}
		for _, flag := range command.flags {
			key := name + " --" + flag.Name
			if !designedFlagName.MatchString(flag.Name) {
				add("rule 5: "+key, key+": a flag name is lowercase and hyphenated")
			}
			// cobratree declares --help on every command, so a module's tree
			// always carries it.
			if command.namespace != "" && flag.Name != commandtree.HelpFlagName &&
				(s.reservedNames[flag.Name] || s.reservedShorthands[flag.Shorthand]) {
				add("rule 5: "+key, key+": the shell reserves this flag; a module never declares it")
			}
			words := strings.Split(flag.Name, "-")
			if flag.TakesValue() && words[len(words)-1] != "variable" &&
				slices.ContainsFunc(words, func(word string) bool { return slices.Contains(secretWords, word) }) {
				add("rule 6: "+key, key+": a secret never takes a value; name the variable that holds it, as --client-secret-variable does")
			}
		}
	}
	for key, message := range consistentFlags(s.commands) {
		add(key, message)
	}
	return findings
}

// consistentFlags reports rule 5 across every command: a flag name keeps one
// type and one shorthand, a shorthand names one flag, and only one name from
// each synonym group is used.
func consistentFlags(commands []designedCommand) map[string]string {
	types := map[string]map[string][]string{}
	shorthands := map[string]map[string][]string{}
	byLetter := map[string]map[string][]string{}
	note := func(into map[string]map[string][]string, key, value, where string) {
		if into[key] == nil {
			into[key] = map[string][]string{}
		}
		into[key][value] = append(into[key][value], where)
	}
	for _, command := range commands {
		for _, flag := range command.flags {
			where := command.name()
			note(types, flag.Name, fmt.Sprintf("%s, takes a value %v", flag.Type, flag.TakesValue()), where)
			note(shorthands, flag.Name, flag.Shorthand, where)
			if flag.Shorthand != "" {
				note(byLetter, flag.Shorthand, flag.Name, where)
			}
		}
	}
	findings := map[string]string{}
	disagree := func(key, what string, seen map[string][]string) {
		if len(seen) < 2 {
			return
		}
		var parts []string
		for value, where := range seen {
			parts = append(parts, fmt.Sprintf("%q in %s", value, where[0]))
		}
		sort.Strings(parts)
		findings["rule 5: "+key] = fmt.Sprintf("%s has more than one %s: %s", key, what, strings.Join(parts, "; "))
	}
	for name, seen := range types {
		disagree("--"+name, "type", seen)
	}
	for name, seen := range shorthands {
		delete(seen, "")
		disagree("--"+name, "shorthand", seen)
	}
	for letter, seen := range byLetter {
		disagree("-"+letter, "flag", seen)
	}
	for _, group := range flagSynonyms {
		used := map[string][]string{}
		for _, name := range group {
			if where, found := types[name]; found {
				for _, commands := range where {
					used[name] = append(used[name], commands...)
				}
			}
		}
		disagree("--"+group[0], "name for one choice", used)
	}
	return findings
}

func startsWithVerb(description string) bool {
	word, _, _ := strings.Cut(strings.TrimSpace(description), " ")
	word = strings.ToLower(strings.TrimRight(word, ",.;:"))
	if word == "" {
		return false
	}
	return slices.Contains(descriptionVerbs, word) || (strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss"))
}

// shellCommands walks the shell's own tree, every visible command below the
// root.
func shellCommands(root *cobra.Command) []designedCommand {
	var commands []designedCommand
	var walk func(command *cobra.Command, path []string)
	walk = func(command *cobra.Command, path []string) {
		for _, child := range command.Commands() {
			if child.Hidden {
				continue
			}
			childPath := append(slices.Clone(path), child.Name())
			commands = append(commands, designedCommand{
				path: childPath, short: child.Short, leaf: !child.HasSubCommands(), flags: cobraFlags(child),
			})
			walk(child, childPath)
		}
	}
	walk(root, nil)
	return commands
}

func cobraFlags(command *cobra.Command) []commandtree.Flag {
	var flags []commandtree.Flag
	seen := map[string]bool{}
	collect := func(flag *pflag.Flag) {
		if seen[flag.Name] || flag.Hidden {
			return
		}
		seen[flag.Name] = true
		flags = append(flags, commandtree.Flag{
			Name: flag.Name, Shorthand: flag.Shorthand, Type: flag.Value.Type(), NoOptDefault: flag.NoOptDefVal,
		})
	}
	command.LocalFlags().VisitAll(collect)
	command.InheritedFlags().VisitAll(collect)
	return flags
}

// reservedShellFlags are the flags the shell reads off a product command line,
// by name and by shorthand.
func reservedShellFlags(root *cobra.Command) (names, shorthands map[string]bool) {
	names, shorthands = map[string]bool{}, map[string]bool{}
	for _, name := range []string{outputFlag, contextFlag, noInputFlag, verboseFlag, commandtree.HelpFlagName} {
		names[name] = true
		flag := root.PersistentFlags().Lookup(name)
		if flag == nil {
			flag = root.Flags().Lookup(name)
		}
		if flag != nil && flag.Shorthand != "" && name != commandtree.HelpFlagName {
			shorthands[flag.Shorthand] = true
		}
	}
	return names, shorthands
}

// moduleTrees builds every module under modules/ and reads the tree it
// declares, the way the installer reads a module it has just unpacked.
func moduleTrees(t *testing.T) map[string]commandtree.Tree {
	t.Helper()
	modulesDir, err := filepath.Abs(filepath.Join("..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(modulesDir)
	if err != nil {
		t.Fatalf("reading %s: %v", modulesDir, err)
	}
	trees := map[string]commandtree.Tree{}
	for _, entry := range entries {
		dir := filepath.Join(modulesDir, entry.Name())
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			continue
		}
		binaries := t.TempDir()
		build := exec.Command("go", "build", "-o", binaries+string(os.PathSeparator), "./cmd/...")
		build.Dir = dir
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("building %s: %v\n%s", entry.Name(), err, output)
		}
		executables, err := os.ReadDir(binaries)
		if err != nil {
			t.Fatal(err)
		}
		for _, executable := range executables {
			answer := filepath.Join(t.TempDir(), "declaration.json")
			declare := exec.Command(filepath.Join(binaries, executable.Name()))
			declare.Env = append(os.Environ(), module.CommandTreeEnv+"="+answer)
			if output, err := declare.CombinedOutput(); err != nil {
				t.Fatalf("asking %s to declare its tree: %v\n%s", executable.Name(), err, output)
			}
			content, err := os.ReadFile(answer)
			if err != nil {
				t.Fatalf("reading %s's declaration: %v", executable.Name(), err)
			}
			var declared module.Declaration
			if err := json.Unmarshal(content, &declared); err != nil {
				t.Fatalf("decoding %s's declaration: %v", executable.Name(), err)
			}
			if declared.CommandTree.Empty() {
				t.Fatalf("%s declares no commands", executable.Name())
			}
			trees[declared.Module.Namespace] = declared.CommandTree
		}
	}
	if len(trees) == 0 {
		t.Fatal("no module under modules/ declared a tree")
	}
	return trees
}
