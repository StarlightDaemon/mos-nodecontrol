package control

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"golang.org/x/sys/unix"
)

func placementFixture(t *testing.T) *Service {
	t.Helper()
	c := config.Defaults()
	c.StateDir = testutil.TempDir(t)
	must(t, os.Chmod(c.StateDir, 0700))
	if tags := ReadTags(c.StateDir); tags == nil || len(tags) != 0 {
		t.Fatal("expected verified empty tags at first use")
	}
	return &Service{Config: c}
}

func TestUnreadablePlacementCannotRelaxRules(t *testing.T) {
	s := placementFixture(t)
	path := filepath.Join(s.Config.StateDir, RulesFile)
	raw := []byte(`{"version":1,"rules":{"lxc/sample":{"needs":["private-marker"],"avoid":[]}}`)
	must(t, os.WriteFile(path, raw, 0600))
	if s.checkRule(t.Context(), "lxc/sample", "unused") == nil {
		t.Error("damaged rule was treated as no rule")
	}
	if _, err := s.saveRule("lxc/different", nil, []string{"other"}); err == nil {
		t.Error("overwrote damaged history")
	}
	after, err := os.ReadFile(path)
	must(t, err)
	if string(after) != string(raw) {
		t.Error("changed the damaged settings")
	}
}

func TestUnreadableTagsCannotSatisfyAvoidance(t *testing.T) {
	s := placementFixture(t)
	path := filepath.Join(s.Config.StateDir, TagsFile)
	raw := []byte(`{"version":1,"tags":["private-marker","invalid tag"]}`)
	must(t, os.WriteFile(path, raw, 0600))
	if unmet(Rule{Avoid: []string{"blocked"}}, ReadTags(s.Config.StateDir)) == "" {
		t.Error("accepted an incomplete list")
	}
	rec := httptest.NewRecorder()
	s.ServePlacement(rec, httptest.NewRequest("GET", "/placement", nil))
	if rec.Code == 200 || strings.Contains(rec.Body.String(), "private-marker") || strings.Contains(rec.Body.String(), s.Config.StateDir) {
		t.Error("published damaged metadata")
	}
	if _, err := s.saveTags(nil); err == nil {
		t.Error("overwrote unreadable tags")
	}
}

func TestPlacementRecordFormat(t *testing.T) {
	if _, err := CleanTags([]string{"private-marker."}); err == nil || strings.Contains(err.Error(), "private-marker") {
		t.Fatal("invalid tag in validation error")
	}
	if _, err := placementFixture(t).saveRule("lxc/sample", []string{"private-marker"}, []string{"private-marker"}); err == nil || strings.Contains(err.Error(), "private-marker") {
		t.Fatal("conflicting tag in validation error")
	}
	const rules = `{"version":1,"rules":{"lxc/sample":{"needs":["gpu"],"avoid":[]}}}`
	for _, text := range []string{
		"", "null", rules + "{}", `{"version":2,"rules":{}}`, `{"version":1,"rules":null}`,
		`{"version":1,"rules":{},"Rules":{}}`, `{"version":1,"rules":{},"extra":true}`,
		strings.Replace(rules, "lxc/sample", "docker/sample", 1),
		strings.Replace(rules, "gpu", "bad value", 1),
		strings.Replace(rules, `["gpu"]`, `[]`, 1),
		strings.Replace(rules, `["gpu"]`, `["gpu","gpu"]`, 1),
		strings.Replace(rules, `[]`, `["gpu"]`, 1),
		strings.Replace(rules, `[]`, `null`, 1),
		strings.Replace(rules, `,"avoid":[]`, "", 1), rules + strings.Repeat(" ", 256<<10),
	} {
		s := placementFixture(t)
		must(t, os.WriteFile(filepath.Join(s.Config.StateDir, RulesFile), []byte(text), 0600))
		if rules, err := s.rules(); err != errPlacementRules || rules != nil {
			t.Fatal("unverified rules accepted")
		}
	}
	for _, in := range [][]string{nil, {"tag", "bad tag"}, {"ok", "ok"}, {"CAPS"}, {""}, strings.Split("a b c d e f g h i j k l m n o p q", " ")} {
		if cleanReceived(in) != nil {
			t.Fatal("invalid peer list was partially trusted")
		}
	}
}

func TestPlacementRecordStorage(t *testing.T) {
	for _, kind := range []string{"missing", "wide directory", "link in path", "link", "hardlink", "fifo", "permission", "directory", "oversized", "locked"} {
		t.Run(kind, func(t *testing.T) {
			s := placementFixture(t)
			dir := s.Config.StateDir
			path := filepath.Join(dir, TagsFile)
			write := func() { must(t, os.WriteFile(path, []byte(`{"version":1,"tags":[]}`), 0600)) }
			switch kind {
			case "missing":
				s.Config.StateDir = filepath.Join(dir, "gone")
			case "wide directory":
				must(t, os.Chmod(dir, 0755))
			case "link in path":
				p := filepath.Join(testutil.TempDir(t), "alias")
				must(t, os.Symlink(filepath.Dir(dir), p))
				s.Config.StateDir = filepath.Join(p, filepath.Base(dir))
			case "link":
				must(t, os.Symlink(filepath.Join(dir, "missing"), path))
			case "hardlink":
				write()
				must(t, os.Link(path, path+".other"))
			case "fifo":
				must(t, unix.Mkfifo(path, 0600))
			case "permission":
				write()
				must(t, os.Chmod(path, 0644))
			case "directory":
				must(t, os.Mkdir(path, 0700))
			case "oversized":
				must(t, os.WriteFile(path, []byte(`{"version":1,"tags":[]}`+strings.Repeat(" ", 8<<10)), 0600))
			case "locked":
				write()
				f, err := os.Open(path)
				must(t, err)
				defer f.Close()
				must(t, unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB))
			}
			if ReadTags(s.Config.StateDir) != nil {
				t.Fatal("unverified storage accepted")
			}
			if _, err := s.saveTags([]string{"test"}); err != errPlacementTags {
				t.Fatal("unverified state replaced")
			}
		})
	}
}

func TestPlacementReplacementDuringEdit(t *testing.T) {
	for _, kind := range []string{"new file", "replaced file", "parent moved", "changed permissions", "changed contents"} {
		t.Run(kind, func(t *testing.T) {
			s := placementFixture(t)
			dir := s.Config.StateDir
			path := filepath.Join(dir, TagsFile)
			if kind != "new file" {
				_, err := s.saveTags([]string{"original"})
				must(t, err)
			}
			var value tagsFile
			err := placementRecord(dir, &value, func() error {
				switch kind {
				case "replaced file":
					must(t, os.Rename(path, path+".old"))
					fallthrough
				case "new file", "changed contents":
					must(t, os.WriteFile(path, []byte("held"), 0600))
				case "parent moved":
					moved := filepath.Join(testutil.TempDir(t), "moved")
					must(t, os.Rename(dir, moved))
					must(t, os.Mkdir(dir, 0700))
				case "changed permissions":
					must(t, os.Chmod(path, 0644))
				}
				value = tagsFile{1, []string{"replacement"}}
				return nil
			})
			if err != errPlacementTags {
				t.Fatal("replacement race accepted")
			}
			if kind != "parent moved" {
				raw, err := os.ReadFile(path)
				must(t, err)
				if strings.Contains(string(raw), "replacement") {
					t.Fatal("changed a replacement")
				}
			}
			matches, err := filepath.Glob(filepath.Join(dir, ".tags.json-*"))
			must(t, err)
			if len(matches) != 0 {
				t.Fatal("temporary file left behind")
			}
		})
	}
}
