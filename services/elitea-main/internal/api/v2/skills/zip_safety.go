package skills

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	posixpath "path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	MaxCompressionRatio     uint64 = 200
	CompressionBombMinBytes uint64 = 1024 * 1024      // 1 MiB
	MaxImportUploadBytes    int64  = 32 * 1024 * 1024 // 32 MiB upload envelope
	MaxZIPMemberCount              = 2000             // total central directory cap before filtering
)

var fixedZIPTimestamp = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// ParsedPluginSkill represents one skill or command extracted from a Claude
// plugin archive (.claude-plugin/plugin.json).
type ParsedPluginSkill struct {
	SourcePath string
	Document   ParsedSkillDocument
	Files      []SkillPackageFileData
}

// IsUnsafeZIPMember reports whether f has an unsafe path (traversal, leading
// slash, backslash, NUL, drive colon, non-UTF-8) or is a symlink.
func IsUnsafeZIPMember(f *zip.File) bool {
	name := f.Name
	if name == "" || !utf8.ValidString(name) {
		return true
	}
	if strings.HasPrefix(name, "/") || strings.ContainsRune(name, '\\') || strings.ContainsRune(name, 0) {
		return true
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" {
		return true
	}
	parts := strings.Split(trimmed, "/")
	if strings.ContainsRune(parts[0], ':') {
		return true
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return true
		}
	}
	if f.Mode()&os.ModeSymlink != 0 {
		return true
	}
	// Check Unix file type bits explicitly: 0o120000 is S_IFLNK.
	if (f.ExternalAttrs>>16)&0o170000 == 0o120000 {
		return true
	}
	return false
}

// IsEncryptedZIPMember reports whether the ZIP general-purpose bit 0 is set.
func IsEncryptedZIPMember(f *zip.File) bool {
	return f.Flags&0x1 != 0
}

// IsCompressionBomb reports whether f exceeds 1 MiB uncompressed and expands
// more than MaxCompressionRatio times its compressed size.
func IsCompressionBomb(f *zip.File) bool {
	if f.UncompressedSize64 <= CompressionBombMinBytes {
		return false
	}
	comp := f.CompressedSize64
	if comp < 1 {
		comp = 1
	}
	// Guard against uint64 overflow on comp * MaxCompressionRatio.
	if comp > ^uint64(0)/MaxCompressionRatio {
		return false
	}
	return f.UncompressedSize64 > comp*MaxCompressionRatio
}

func isOSLitterName(name string) bool {
	if strings.HasPrefix(name, "__MACOSX/") || name == "__MACOSX" {
		return true
	}
	return posixpath.Base(strings.TrimSuffix(name, "/")) == ".DS_Store"
}

func openValidatedZIP(raw []byte) (*zip.Reader, []*zip.File, error) {
	if int64(len(raw)) > MaxImportUploadBytes {
		return nil, nil, apierr.BadRequest(fmt.Sprintf("ZIP upload exceeds %s limit", describeSize(MaxImportUploadBytes)))
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, nil, apierr.BadRequest("the file is not a valid ZIP archive")
	}
	if len(zr.File) > MaxZIPMemberCount {
		return nil, nil, apierr.BadRequest(fmt.Sprintf("ZIP archive contains more than %d entries", MaxZIPMemberCount))
	}

	members := make([]*zip.File, 0, len(zr.File))
	for _, f := range zr.File {
		if IsUnsafeZIPMember(f) {
			return nil, nil, apierr.BadRequest(fmt.Sprintf("%q cannot be unpacked safely", f.Name))
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			continue
		}
		if isOSLitterName(f.Name) {
			continue
		}
		if IsEncryptedZIPMember(f) {
			return nil, nil, apierr.BadRequest(fmt.Sprintf("%q is encrypted; export the skill without a password", f.Name))
		}
		if IsCompressionBomb(f) {
			return nil, nil, apierr.BadRequest(fmt.Sprintf("%q exceeds safe compression ratio", f.Name))
		}
		if f.UncompressedSize64 > uint64(MaxFileSizeBytes) {
			return nil, nil, apierr.BadRequest(fmt.Sprintf(
				"file %q is %s; maximum allowed per file is %s",
				f.Name, describeSize(int64(f.UncompressedSize64)), describeSize(MaxFileSizeBytes),
			))
		}
		members = append(members, f)
	}
	return zr, members, nil
}

func isUTF8TextNoNUL(b []byte) bool {
	return bytes.IndexByte(b, 0) < 0 && utf8.Valid(b)
}

func readZIPMemberBytes(f *zip.File, remainingBudget *int64) ([]byte, error) {
	// Compute strict runtime inflation ceiling to defeat forged headers.
	perFileMax := uint64(MaxFileSizeBytes)
	comp := f.CompressedSize64
	if comp < 1 {
		comp = 1
	}
	ratioCap := uint64(MaxFileSizeBytes)
	if comp <= ^uint64(0)/MaxCompressionRatio {
		c := comp * MaxCompressionRatio
		if c < CompressionBombMinBytes {
			c = CompressionBombMinBytes
		}
		if c < ratioCap {
			ratioCap = c
		}
	}
	readLimit := perFileMax
	if ratioCap < readLimit {
		readLimit = ratioCap
	}
	if remainingBudget != nil {
		if *remainingBudget <= 0 {
			return nil, apierr.BadRequest(fmt.Sprintf("package files exceed %s limit", describeSize(MaxPackageSizeBytes)))
		}
		if uint64(*remainingBudget) < readLimit {
			readLimit = uint64(*remainingBudget)
		}
	}

	rc, err := f.Open()
	if err != nil {
		return nil, apierr.BadRequest(fmt.Sprintf("%q could not be read from the ZIP", f.Name))
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(io.LimitReader(rc, int64(readLimit)+1))
	if err != nil {
		return nil, apierr.BadRequest(fmt.Sprintf("%q could not be read from the ZIP", f.Name))
	}
	actual := uint64(len(data))
	if actual > ratioCap {
		return nil, apierr.BadRequest(fmt.Sprintf("%q exceeds safe compression ratio", f.Name))
	}
	if actual > perFileMax {
		return nil, apierr.BadRequest(fmt.Sprintf("%q exceeds safe uncompressed size limit", f.Name))
	}
	if remainingBudget != nil {
		if int64(actual) > *remainingBudget {
			return nil, apierr.BadRequest(fmt.Sprintf("package files exceed %s limit", describeSize(MaxPackageSizeBytes)))
		}
		*remainingBudget -= int64(actual)
	}
	return data, nil
}

func findSkillMD(members []*zip.File) (*zip.File, error) {
	var atRoot []*zip.File
	var inFolder []*zip.File
	for _, f := range members {
		if strings.EqualFold(posixpath.Base(f.Name), InstructionsFileName) {
			slashes := strings.Count(f.Name, "/")
			switch slashes {
			case 0:
				atRoot = append(atRoot, f)
			case 1:
				inFolder = append(inFolder, f)
			}
		}
	}
	found := atRoot
	if len(found) == 0 {
		found = inFolder
	}
	if len(found) != 1 {
		return nil, apierr.BadRequest(fmt.Sprintf(
			"a skill ZIP must hold exactly one SKILL.md, at the root or inside one top-level folder; found %d",
			len(found),
		))
	}
	return found[0], nil
}

func readSkillPackageFromMembers(skillMD *zip.File, pkgFiles []*zip.File, rootPrefix string, remainingBudget *int64) (string, []SkillPackageFileData, error) {
	if len(pkgFiles) > MaxPackageFiles {
		return "", nil, apierr.BadRequest(fmt.Sprintf("a skill version can hold at most %d files", MaxPackageFiles))
	}
	var declaredTotal uint64
	for _, f := range pkgFiles {
		declaredTotal += f.UncompressedSize64
		if declaredTotal > uint64(MaxPackageSizeBytes) {
			return "", nil, apierr.BadRequest(fmt.Sprintf("package files exceed %s limit", describeSize(MaxPackageSizeBytes)))
		}
	}

	mdBytes, err := readZIPMemberBytes(skillMD, remainingBudget)
	if err != nil {
		return "", nil, err
	}
	mdBytes = bytes.TrimPrefix(mdBytes, []byte{0xEF, 0xBB, 0xBF})
	if !isUTF8TextNoNUL(mdBytes) {
		return "", nil, apierr.BadRequest(fmt.Sprintf("%q is not valid UTF-8 text", skillMD.Name))
	}
	skillText := string(mdBytes)
	if strings.TrimSpace(skillText) == "" {
		return "", nil, apierr.BadRequest(fmt.Sprintf("%q is empty", skillMD.Name))
	}

	entries := make([]SkillPackageFileData, 0, len(pkgFiles))
	for _, f := range pkgFiles {
		relPath := strings.TrimPrefix(f.Name, rootPrefix)
		data, err := readZIPMemberBytes(f, remainingBudget)
		if err != nil {
			return "", nil, err
		}
		entry, err := BuildSkillFileEntry(relPath, data)
		if err != nil {
			return "", nil, err
		}
		entries = append(entries, entry)
	}
	if err := ValidatePackageEntries(entries); err != nil {
		return "", nil, err
	}
	return skillText, entries, nil
}

// ReadSkillZIP extracts SKILL.md and validated package files from a single-skill
// .zip or .skill archive.
func ReadSkillZIP(raw []byte) (string, []SkillPackageFileData, error) {
	_, members, err := openValidatedZIP(raw)
	if err != nil {
		return "", nil, err
	}
	skillMD, err := findSkillMD(members)
	if err != nil {
		return "", nil, err
	}
	root := strings.TrimSuffix(skillMD.Name, posixpath.Base(skillMD.Name))
	pkgFiles := make([]*zip.File, 0, len(members))
	for _, f := range members {
		if f == skillMD {
			continue
		}
		if root != "" && !strings.HasPrefix(f.Name, root) {
			return "", nil, apierr.BadRequest(fmt.Sprintf("%q is outside the skill folder %q", f.Name, strings.TrimSuffix(root, "/")))
		}
		pkgFiles = append(pkgFiles, f)
	}
	remaining := MaxPackageSizeBytes
	return readSkillPackageFromMembers(skillMD, pkgFiles, root, &remaining)
}

func findPluginRoot(members []*zip.File) (string, bool, error) {
	var roots []string
	seen := map[string]bool{}
	for _, f := range members {
		if f.Name == ".claude-plugin/plugin.json" {
			if !seen[""] {
				seen[""] = true
				roots = append(roots, "")
			}
			continue
		}
		if strings.HasSuffix(f.Name, "/.claude-plugin/plugin.json") && strings.Count(f.Name, "/") == 2 {
			r := strings.TrimSuffix(f.Name, ".claude-plugin/plugin.json")
			if !seen[r] {
				seen[r] = true
				roots = append(roots, r)
			}
		}
	}
	if len(roots) > 1 {
		return "", false, apierr.BadRequest("the ZIP holds more than one plugin; import them one at a time")
	}
	if len(roots) == 0 {
		return "", false, nil
	}
	return roots[0], true, nil
}

func isPluginSkillMD(name, skillsDir string) bool {
	if !strings.HasPrefix(name, skillsDir) {
		return false
	}
	rel := strings.TrimPrefix(name, skillsDir)
	return strings.Count(rel, "/") == 1 && strings.EqualFold(posixpath.Base(rel), InstructionsFileName)
}

func isPluginCommand(name, commandsDir string) bool {
	return strings.HasPrefix(name, commandsDir) && strings.HasSuffix(strings.ToLower(name), ".md")
}

// ReadPluginZIP parses a Claude plugin ZIP holding .claude-plugin/plugin.json,
// extracting every skills/*/SKILL.md (with its package files) and commands/*.md.
func ReadPluginZIP(raw []byte) ([]ParsedPluginSkill, bool, error) {
	_, members, err := openValidatedZIP(raw)
	if err != nil {
		return nil, false, err
	}
	root, found, err := findPluginRoot(members)
	if err != nil || !found {
		return nil, false, err
	}

	skillsDir := root + "skills/"
	commandsDir := root + "commands/"

	var relevant []*zip.File
	var totalSize uint64
	for _, f := range members {
		if strings.HasPrefix(f.Name, skillsDir) || isPluginCommand(f.Name, commandsDir) {
			relevant = append(relevant, f)
			totalSize += f.UncompressedSize64
		}
	}
	if len(relevant) == 0 {
		return nil, false, nil
	}
	if len(relevant) > MaxPackageFiles {
		return nil, true, apierr.BadRequest(fmt.Sprintf("a plugin can hold at most %d skill and command files", MaxPackageFiles))
	}
	if totalSize > uint64(MaxPackageSizeBytes) {
		return nil, true, apierr.BadRequest(fmt.Sprintf("plugin skills and commands exceed %s limit", describeSize(MaxPackageSizeBytes)))
	}

	remaining := MaxPackageSizeBytes
	var packages []ParsedPluginSkill
	for _, skillMD := range relevant {
		if !isPluginSkillMD(skillMD.Name, skillsDir) {
			continue
		}
		folder := strings.TrimSuffix(skillMD.Name, posixpath.Base(skillMD.Name))
		var files []*zip.File
		for _, f := range relevant {
			if f != skillMD && strings.HasPrefix(f.Name, folder) {
				files = append(files, f)
			}
		}
		mdText, entries, err := readSkillPackageFromMembers(skillMD, files, folder, &remaining)
		if err != nil {
			return nil, true, apierr.BadRequest(fmt.Sprintf("%q: %s", skillMD.Name, err.Error()))
		}
		doc, err := ParseAndValidateSkillMarkdown(mdText)
		if err != nil {
			return nil, true, apierr.BadRequest(fmt.Sprintf("%q: %s", skillMD.Name, err.Error()))
		}
		packages = append(packages, ParsedPluginSkill{
			SourcePath: skillMD.Name,
			Document:   doc,
			Files:      entries,
		})
	}

	for _, cmd := range relevant {
		if !isPluginCommand(cmd.Name, commandsDir) {
			continue
		}
		cmdBytes, err := readZIPMemberBytes(cmd, &remaining)
		if err != nil {
			return nil, true, apierr.BadRequest(fmt.Sprintf("%q: %s", cmd.Name, err.Error()))
		}
		cmdBytes = bytes.TrimPrefix(cmdBytes, []byte{0xEF, 0xBB, 0xBF})
		if !isUTF8TextNoNUL(cmdBytes) {
			return nil, true, apierr.BadRequest(fmt.Sprintf("%q is not valid UTF-8 text", cmd.Name))
		}
		doc, err := CommandToSkillDocument(strings.TrimPrefix(cmd.Name, commandsDir), string(cmdBytes))
		if err != nil {
			return nil, true, apierr.BadRequest(fmt.Sprintf("%q: %s", cmd.Name, err.Error()))
		}
		packages = append(packages, ParsedPluginSkill{
			SourcePath: cmd.Name,
			Document:   doc,
		})
	}

	if len(packages) == 0 {
		return nil, false, nil
	}
	return packages, true, nil
}

// BuildSkillZIP creates a deterministic archive containing <folder>/SKILL.md
// and all package files with fixed timestamps and 0644 file permissions.
func BuildSkillZIP(folder, skillMD string, files []SkillPackageFileData) ([]byte, error) {
	if folder == "" {
		folder = "skill"
	}
	sorted := make([]SkillPackageFileData, len(files))
	copy(sorted, files)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Entry.Path < sorted[j].Entry.Path
	})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	writeMember := func(relPath string, data []byte) error {
		hdr := &zip.FileHeader{
			Name:     folder + "/" + relPath,
			Method:   zip.Deflate,
			Modified: fixedZIPTimestamp,
		}
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}

	if err := writeMember("SKILL.md", []byte(skillMD)); err != nil {
		return nil, err
	}
	for _, f := range sorted {
		if err := writeMember(f.Entry.Path, f.Data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
