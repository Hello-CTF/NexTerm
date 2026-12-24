package sync

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// goSource is the code of the program without its tests, with the texts its constants stand for.
type goSource struct {
	files map[string][]*ast.File // by directory
	texts map[string]string      // "directory.name"
	short map[string][]string    // the same by "package.name"
}

func readGoSource(t *testing.T) *goSource {
	t.Helper()
	source := &goSource{files: map[string][]*ast.File{}, texts: map[string]string{}, short: map[string][]string{}}
	for _, root := range []string{"../../internal", "../../cmd"} {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			dir := filepath.ToSlash(filepath.Dir(path))
			source.files[dir] = append(source.files[dir], file)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A constant can be made of others, also of another package.
	for range 3 {
		for dir, files := range source.files {
			for _, file := range files {
				for _, declaration := range file.Decls {
					general, ok := declaration.(*ast.GenDecl)
					if !ok {
						continue
					}
					for _, spec := range general.Specs {
						values, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for index, value := range values.Values {
							if text, ok := source.text(dir, value); ok && index < len(values.Names) {
								name := values.Names[index].Name
								source.texts[dir+"."+name] = text
								if short := file.Name.Name + "." + name; !slices.Contains(source.short[short], text) {
									source.short[short] = append(source.short[short], text)
								}
							}
						}
					}
				}
			}
		}
	}
	return source
}

func (s *goSource) text(dir string, value ast.Expr) (string, bool) {
	switch value := value.(type) {
	case *ast.BasicLit:
		text, err := strconv.Unquote(value.Value)
		return text, err == nil && value.Kind == token.STRING
	case *ast.ParenExpr:
		return s.text(dir, value.X)
	case *ast.Ident:
		text, ok := s.texts[dir+"."+value.Name]
		return text, ok
	case *ast.SelectorExpr:
		if name, ok := value.X.(*ast.Ident); ok {
			if texts := s.short[name.Name+"."+value.Sel.Name]; len(texts) == 1 {
				return texts[0], true
			}
		}
	case *ast.BinaryExpr:
		first, ok := s.text(dir, value.X)
		second, both := s.text(dir, value.Y)
		return first + second, ok && both && value.Op == token.ADD
	}
	return "", false
}

// functions calls visit for every function of the program.
func (s *goSource) functions(visit func(dir, pkg string, function *ast.FuncDecl)) {
	for _, dir := range slices.Sorted(maps.Keys(s.files)) {
		for _, file := range s.files[dir] {
			for _, declaration := range file.Decls {
				if function, ok := declaration.(*ast.FuncDecl); ok && function.Body != nil {
					visit(dir, file.Name.Name, function)
				}
			}
		}
	}
}

func addends(value ast.Expr) []ast.Expr {
	if sum, ok := value.(*ast.BinaryExpr); ok && sum.Op == token.ADD {
		return append(addends(sum.X), addends(sum.Y)...)
	}
	return []ast.Expr{value}
}

// inspectSums calls visit for every sum, once and not again for its parts.
func inspectSums(body ast.Node, visit func([]ast.Expr)) {
	ast.Inspect(body, func(node ast.Node) bool {
		if sum, ok := node.(*ast.BinaryExpr); ok && sum.Op == token.ADD {
			visit(addends(sum))
			return false
		}
		return true
	})
}

var (
	settingPrefix = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)*\.$`)
	settingSuffix = regexp.MustCompile(`^\.[a-z_]+$`)
	namesOwner    = regexp.MustCompile(`(?i)(user|owner|account)(id)?$`)
)

func expressionName(value ast.Expr) string {
	switch value := value.(type) {
	case *ast.Ident:
		return value.Name
	case *ast.SelectorExpr:
		return value.Sel.Name
	case *ast.CallExpr:
		return expressionName(value.Fun)
	}
	return ""
}

// userSettings finds the keys of settings that name an account. unread are the places it cannot follow, and suffixes the
// endings that a key gets afterwards.
func (s *goSource) userSettings() (keys, suffixes, unread map[string]string) {
	keys, suffixes, unread = map[string]string{}, map[string]string{}, map[string]string{}
	builders := map[string]int{} // functions that add the account to the key in this parameter, by package and name
	s.functions(func(dir, pkg string, function *ast.FuncDecl) {
		place := pkg + "." + function.Name.Name
		var parameters []string
		for _, field := range function.Type.Params.List {
			for _, name := range field.Names {
				parameters = append(parameters, name.Name)
			}
		}
		inspectSums(function.Body, func(parts []ast.Expr) {
			before, known, last := "", true, 0
			for index, part := range parts {
				text, ok := s.text(dir, part)
				if !ok {
					known = known && index == 0
					continue
				}
				if index > 0 && index == len(parts)-1 && settingSuffix.MatchString(text) && strings.Contains(function.Name.Name, "Key") {
					suffixes[text] = place
				}
				if before += text; index+1 == len(parts) || !strings.HasSuffix(before, ".") {
					continue
				}
				last = index
				if _, literal := s.text(dir, parts[last+1]); literal {
					continue
				}
				owner := namesOwner.MatchString(expressionName(parts[last+1]))
				switch {
				case strings.HasSuffix(before, ".user.") && before == ".user.":
					if parameter := slices.Index(parameters, expressionName(parts[0])); parameter >= 0 {
						builders[place] = parameter
					} else {
						unread[place] = "the start of a key"
					}
				case known && settingPrefix.MatchString(before) && (owner || strings.Contains("."+before, ".user.")):
					key := before + "<id>"
					if last+2 < len(parts) {
						key += "."
					}
					keys[key] = place
				}
				return
			}
		})
	})
	s.functions(func(dir, pkg string, function *ast.FuncDecl) {
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := expressionName(call.Fun)
			if _, other := call.Fun.(*ast.Ident); other {
				name = pkg + "." + name
			} else if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
				name = expressionName(selector.X) + "." + name
			}
			parameter, ok := builders[name]
			if !ok || parameter >= len(call.Args) {
				return true
			}
			if text, ok := s.text(dir, call.Args[parameter]); ok {
				keys[text+".user.<id>"] = pkg + "." + function.Name.Name
			} else {
				unread[pkg+"."+function.Name.Name] = "calls " + name
			}
			return true
		})
	})
	return keys, suffixes, unread
}

// Every key that the program can write for an account has a line. Without one a single message to the assistant can
// block the deletion for ever. This reads the code, so that a new key fails here and not on a server.
func TestE2EEWorkspaceNamesEverySettingOfTheProgram(t *testing.T) {
	const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	source := readGoSource(t)
	keys, suffixes, unread := source.userSettings()
	// The scan cannot follow these. What they write is named here.
	for place, written := range map[string][]string{
		"upgrade.newAISettingsMigration": openAISettingsOfTheUpgrade(t, source),
		"upgrade.targetOf":               nil, // the same keys
	} {
		delete(unread, place)
		for _, key := range written {
			keys[key+".user.<id>"] = place
		}
	}
	for place, why := range unread {
		t.Errorf("%s: %s cannot be read here. Name its keys in this test.", place, why)
	}
	for suffix, written := range map[string][]string{
		".clocks":   {"ai.device_permission.user.<id>.clocks"},
		".migrated": {"ai.max_turns.user.<id>.migrated", "ai.record_evidence.user.<id>.migrated"},
		".tmp":      nil, // of files
		".pub":      nil,
	} {
		delete(suffixes, suffix)
		for _, key := range written {
			keys[key] = suffix
		}
	}
	for suffix, place := range suffixes {
		t.Errorf("%s adds %q to a key. Name the whole keys in this test.", place, suffix)
	}
	for _, known := range []string{"ai.run_settings.confirmed.user.<id>", "ai.cron_connect_opt_in.user.<id>", "user.layout.<id>", "sync.cursor.<id>", "ai.grant_rules.user.<id>"} {
		if keys[known] == "" {
			t.Errorf("the scan does not find %s", known)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if strings.HasPrefix(key, settingE2EEPrefix) {
			continue // only on a device that is signed in to a server
		}
		if matchWorkspaceSetting(strings.ReplaceAll(key, "<id>", id), id) == nil {
			t.Errorf("%s, written in %s, has no line in workspaceKinds", key, keys[key])
		}
	}
}

func openAISettingsOfTheUpgrade(t *testing.T, source *goSource) (keys []string) {
	t.Helper()
	for dir, files := range source.files {
		for _, file := range files {
			ast.Inspect(file, func(node ast.Node) bool {
				if values, ok := node.(*ast.ValueSpec); ok && len(values.Names) == 1 && values.Names[0].Name == "openAISettingKeys" && len(values.Values) == 1 {
					for _, element := range values.Values[0].(*ast.CompositeLit).Elts {
						key, ok := source.text(dir, element)
						if !ok {
							t.Errorf("a key in openAISettingKeys cannot be read")
						}
						if key != store.AIProfilesSettingKey { // its key has another form, which the scan finds
							keys = append(keys, key)
						}
					}
				}
				return true
			})
		}
	}
	if len(keys) == 0 {
		t.Error("openAISettingKeys is not there any more")
	}
	return keys
}

// Every entry of the data directory that the program names is known there. What it holds for an account is found by the
// files of the server, see TestWorkspaceFilesAreThoseOfTheAccount.
func TestE2EEWorkspaceNamesEveryFileOfTheProgram(t *testing.T) {
	found := map[string]string{}
	source := readGoSource(t)
	source.functions(func(dir, pkg string, function *ast.FuncDecl) {
		// The agent has a directory of its own, and these two go through the entries that are there.
		if dir == "../../internal/fleet/agent" || dir == "../../internal/platform" && function.Name.Name == "removeLocalData" ||
			dir == "../../internal/server" && function.Name.Name == "Others" {
			return
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || expressionName(call.Fun) != "Join" || len(call.Args) < 2 || !strings.EqualFold(expressionName(call.Args[0]), "dataDir") {
				return true
			}
			name, ok := source.text(dir, call.Args[1])
			if !ok {
				name = "? " + expressionName(call.Args[1])
			}
			found[name] = pkg + "." + function.Name.Name
			return true
		})
	})
	if found["inventory-ssh-watches.json"] == "" {
		t.Error("the scan does not find the watches of the inventory")
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if !platform.IsServerDataEntry(name) {
			t.Errorf("%s, used in %s, is not known", name, found[name])
		}
	}
}
