package repos

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// reviewedNotPictureColumns are columns whose name looks like a picture and whose
// content was reviewed and is not an address of a stored picture. Each entry
// carries the reason; a new one needs a reviewer.
var reviewedNotPictureColumns = map[string]string{}

var (
	createTableLine = regexp.MustCompile(`(?i)CREATE TABLE\s+(?:IF NOT EXISTS\s+)?([\w."]+)`)
	alterTableLine  = regexp.MustCompile(`(?i)ALTER TABLE\s+(?:IF EXISTS\s+)?(?:ONLY\s+)?([\w."]+)`)
	textColumnLine  = regexp.MustCompile(`(?i)^\s*(?:ADD COLUMN\s+(?:IF NOT EXISTS\s+)?)?"?([a-z][a-z_0-9]*)"?\s+(?:text|jsonb?|varchar(?:\(\d+\))?|character varying(?:\(\d+\))?|citext)\b`)
	pictureWords    = map[string]bool{"icon": true, "avatar": true, "picture": true, "image": true, "logo": true, "thumbnail": true, "photo": true, "banner": true}
)

// pictureNamed: a word of the column name says it holds a picture.
func pictureNamed(column string) bool {
	for _, word := range strings.Split(column, "_") {
		if pictureWords[word] {
			return true
		}
	}
	return false
}

// A column that can hold the address of a stored picture (icon, avatar, avatar_pack,
// picture, image...) must be read by the references that the purge of a deleted
// project and the orphan sweep keep pictures by, or be listed here as reviewed. A
// row whose picture is not read lets the purge delete a picture that something
// still shows.
func TestEveryColumnThatCanNameAPictureIsInTheReferenceList(t *testing.T) {
	known := map[string]bool{}
	for _, c := range pictureExtraTenantColumns {
		known[c[0]+"."+c[1]] = true
	}
	for _, c := range pictureExtraSharedColumns {
		known[c[1]+"."+c[2]] = true
	}
	for _, c := range agentMediaTenantColumns {
		known[c[0]+"."+c[1]] = true
	}
	for _, c := range agentMediaSharedColumns {
		known[c[1]+"."+c[2]] = true
	}
	root := filepath.Join("..", "..", "..", "..", "migrations")
	var scanned, matched int
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".sql") {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		table := ""
		for _, line := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "--") {
				continue
			}
			if m := createTableLine.FindStringSubmatch(line); m != nil {
				table = m[1]
			}
			if m := alterTableLine.FindStringSubmatch(line); m != nil {
				table = m[1]
			}
			m := textColumnLine.FindStringSubmatch(line)
			if m == nil || table == "" || !pictureNamed(m[1]) {
				continue
			}
			matched++
			name := strings.ReplaceAll(table, `"`, "")
			name = name[strings.LastIndex(name, ".")+1:] + "." + m[1]
			if known[name] {
				continue
			}
			if reason, ok := reviewedNotPictureColumns[name]; ok && reason != "" {
				continue
			}
			t.Errorf("%s: column %s can hold a picture address and is neither read by the picture references "+
				"(agent_media_references.go) nor listed in reviewedNotPictureColumns with a reason", path, name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 100 || matched == 0 {
		t.Fatalf("the scan looked at %d files and found %d picture-named columns: the guard measures nothing", scanned, matched)
	}
}
