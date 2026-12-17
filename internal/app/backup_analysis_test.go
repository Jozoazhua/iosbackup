package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupAnalysisFullManifest(t *testing.T) {
	_, m, src := indexCoordinatorTestApp(t)
	m.store.limits.PreviewEntries = 1
	a, b, c := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	if err := os.Mkdir(filepath.Join(src.Directory, "aa"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"aa/" + a: "photo", b: "video data", c: ""} {
		if err := os.WriteFile(filepath.Join(src.Directory, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	rows := [][]string{
		{a, "AppDomain-com.sample", "Documents/1.HEIC", "1"},
		{b, "AppDomain-com.sample", "Documents/2.MOV", "1"},
		{c, "HomeDomain", "Library/SMS/Attachments/p.jpg", "1"},
		{strings.Repeat("d", 40), "AppDomainGroup-group.sample", "db", "1"},
		{"../../bad", "HomeDomain", "Library/SMS/sms.db", "1"},
		{a, "HomeDomain", "folder", "2"}, {b, "HomeDomain", "link", "4"},
	}
	candidate, err := m.store.prepare(t.Context(), src, "manifest-v1", func(emit func([]string) error) error {
		for _, row := range rows {
			if err := emit(row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer candidate.discard()
	if _, err := m.store.publish(src, indexTestOverview(), candidate, nil); err != nil {
		t.Fatal(err)
	}
	saved, err := m.store.load(src)
	if err != nil {
		t.Fatal(err)
	}
	l := saved.FileList
	s := l.Analysis
	if l.PreviewCount != 1 || *l.EntryCount != 7 || s == nil || s.Files != 5 || s.Bytes != 15 || s.Unknown != 2 {
		t.Fatalf("list %+v analysis %+v", l, s)
	}
	if len(s.Apps) != 2 || s.Apps[0].Name != "AppDomain-com.sample" || s.Apps[0].Bytes != 15 || s.Apps[1].Unknown != 1 {
		t.Fatalf("apps %+v", s.Apps)
	}
	if len(s.Largest) != 2 || s.Largest[0].Path != "Documents/2.MOV" || s.Largest[0].Bytes != 10 {
		t.Fatalf("largest %+v", s.Largest)
	}
	if len(s.Categories) != 4 || s.Categories[0].Name != "videos" || s.Categories[1].Name != "photos" {
		t.Fatalf("categories %+v", s.Categories)
	}
	stale, err := m.store.publish(src, indexTestOverview(), nil, errBackupIndexUnavailable)
	if err != nil || stale.FileList.Freshness != "stale" || stale.FileList.Analysis == nil || stale.FileList.Analysis.Bytes != 15 {
		t.Fatalf("refresh %+v %v", stale, err)
	}
	online, err := m.store.prepare(context.Background(), src, "online-v1", indexTestRows(1))
	if err != nil {
		t.Fatal(err)
	}
	defer online.discard()
	if online.list.Analysis != nil {
		t.Fatal("online rows must not be analyzed")
	}
}

func TestBackupAnalysisUnsafeObjects(t *testing.T) {
	_, m, src := indexCoordinatorTestApp(t)
	for _, name := range []string{"aa", strings.Repeat("b", 40)} {
		if err := os.Symlink(".", filepath.Join(src.Directory, name)); err != nil {
			t.Fatal(err)
		}
		_, err := m.store.prepare(t.Context(), src, "manifest-v1", func(emit func([]string) error) error {
			return emit([]string{strings.Repeat(name[:1], 40), "HomeDomain", "test", "1"})
		})
		if !errors.Is(err, errBackupIndexUnsafeSource) {
			t.Fatalf("unsafe %s: %v", name, err)
		}
	}
}

func TestBackupAnalysisRanking(t *testing.T) {
	var a backupAnalysisBuilder
	for i := 1; i <= 25; i++ {
		if err := a.add(backupIndexRecord{Domain: "HomeDomain", RelativePath: fmt.Sprintf("Library/SMS/%d.jpg", i)}, int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	s := a.finish()
	if len(s.Largest) != 10 || s.Largest[0].Bytes != 25 || s.Largest[9].Bytes != 16 || len(s.Categories) != 1 || s.Categories[0].Name != "messages" {
		t.Fatalf("%+v", s)
	}
}

func TestBackupAnalysisSQLite(t *testing.T) {
	binary := os.Getenv("IOSBK_TEST_SQLITE3")
	if binary == "" {
		t.Skip("set IOSBK_TEST_SQLITE3 to test with sqlite3")
	}
	app, m, src := indexCoordinatorTestApp(t)
	writeIndexFixture(t, src.Directory, "Manifest.plist", "<plist><dict><key>IsEncrypted</key><false/></dict></plist>")
	writeIndexFixture(t, src.Directory, strings.Repeat("a", 40), "payload")
	query := `CREATE TABLE Files(fileID TEXT,domain TEXT,relativePath TEXT,flags INTEGER);
	WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<5001)
	INSERT INTO Files SELECT printf('%040x',i),'HomeDomain','folder/'||i,2 FROM seq;
	INSERT INTO Files VALUES ('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','MediaDomain','DCIM/test.mov',1);`
	if err := newExecCmd(t.Context(), binary, filepath.Join(src.Directory, "Manifest.db"), query).Run(); err != nil {
		t.Fatal(err)
	}
	app.manifestRows = func(ctx context.Context, p string, emit func(backupManifestRow) error) error {
		return streamBackupManifestRowsCommand(ctx, binary, p, emit)
	}
	src, err := app.resolveBackupIndexSource(t.Context(), src.UDID)
	if err != nil {
		t.Fatal(err)
	}
	m.request(src, true)
	waitIndexJob(t, m, src.UDID)
	got, err := m.snapshot(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := got.FileList.Analysis
	if got.FileList.PreviewCount != 5000 || s == nil || s.Files != 1 || s.Bytes != 7 || len(s.Largest) != 1 || s.Largest[0].Path != "DCIM/test.mov" {
		t.Fatalf("preview=%d analysis=%+v refresh=%+v", got.FileList.PreviewCount, s, got.Refresh)
	}
}

func TestBackupAnalysisCacheLimit(t *testing.T) {
	_, m, src := indexCoordinatorTestApp(t)
	m.store.limits.PreviewEntries = 0
	const count = 4200
	candidate, err := m.store.prepare(t.Context(), src, "manifest-v1", func(emit func([]string) error) error {
		for i := range count {
			if err := emit([]string{"unknown", fmt.Sprintf("AppDomain-com.example.%04d", i), "db", "1"}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer candidate.discard()
	if _, err = m.store.publish(src, indexTestOverview(), candidate, nil); err != nil {
		t.Fatal(err)
	}
	saved, err := m.store.load(src)
	if err != nil {
		t.Fatal(err)
	}
	s := saved.FileList.Analysis
	if s == nil || !s.AppsTruncated || len(s.Apps) == 0 || len(s.Apps) >= count || s.Files != count || s.Unknown != count || s.Categories[0].Files != count || len(s.Largest) != 0 {
		t.Fatal("app list limits must preserve the full category counts and the complete index")
	}
}

func TestAnalysisGroupDrilldown(t *testing.T) {
	var builder backupAnalysisBuilder
	for i := 1; i <= 16; i++ {
		if err := builder.add(backupIndexRecord{Domain: "CameraRollDomain", RelativePath: fmt.Sprintf("DCIM/%d.mov", i)}, int64(100+i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 8; i++ {
		if err := builder.add(backupIndexRecord{Domain: "AppDomain-com.sample", RelativePath: fmt.Sprintf("Documents/%d.jpg", i)}, int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	a := builder.finish()
	g := a.groups(map[string]string{"com.sample": "示例"})
	if len(g["videos"].Files) != 10 || len(g["photos"].Files) != 8 || g["photos"].Files[0].Bytes != 8 || a.Largest[9].Bytes != 107 {
		t.Fatalf("independent group ranking: %+v", g)
	}
	if app := g["AppDomain-com.sample"]; app.DisplayName != "示例" || len(app.Files) != 5 || app.Files[4].Bytes != 4 {
		t.Fatalf("app detail: %+v", app)
	}
}

func TestAnalysisAppNames(t *testing.T) {
	app, m, src := indexCoordinatorTestApp(t)
	writeIndexFixture(t, src.Directory, "Manifest.plist", "<plist><dict><key>IsEncrypted</key><false/></dict></plist>")
	writeIndexFixture(t, src.Directory, "Info.plist", `<plist><dict><key>Applications</key><dict>
	<key>com.sample</key><dict><key>CFBundleDisplayName</key><string>示例</string></dict>
	<key>com.other</key><dict><key>iTunesMetadata</key><data>PHBsaXN0PjxkaWN0PjxrZXk+aXRlbU5hbWU8L2tleT48c3RyaW5nPk90aGVyPC9zdHJpbmc+PC9kaWN0PjwvcGxpc3Q+</data></dict>
	</dict></dict></plist>`)
	writeIndexFixture(t, src.Directory, "Manifest.db", "SQLite format 3\x00fixture")
	writeIndexFixture(t, src.Directory, strings.Repeat("a", 40), "photo")
	app.manifestRows = func(ctx context.Context, p string, emit func(backupManifestRow) error) error {
		for _, domain := range []string{"AppDomain-com.sample", "AppDomain-com.other"} {
			if err := emit(backupManifestRow{Domain: domain, RelativePath: "a.jpg", FileID: strings.Repeat("a", 40), Flags: 1}); err != nil {
				return err
			}
		}
		return nil
	}
	src, err := app.resolveBackupIndexSource(t.Context(), src.UDID)
	if err != nil {
		t.Fatal(err)
	}
	m.request(src, true)
	waitIndexJob(t, m, src.UDID)
	got, err := m.snapshot(src, nil)
	if err != nil || got.AnalysisGroups["AppDomain-com.sample"].DisplayName != "示例" || got.AnalysisGroups["AppDomain-com.other"].DisplayName != "Other" {
		t.Fatalf("names: %+v %v", got.AnalysisGroups, err)
	}
	src.Fingerprint = "changed"
	if got, _ := m.snapshot(src, nil); got.AnalysisGroups != nil {
		t.Fatal("crossed source fingerprints")
	}
}

func TestBackupAnalysisReusesOnlyShardedObjectSizes(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("ab", 0700); err != nil {
		t.Fatal(err)
	}
	id, flat := strings.Repeat("ab", 20), strings.Repeat("c", 40)
	for name, body := range map[string]string{"ab/" + id: "", flat: "123", "ab/" + flat: "bad shard", "Info.plist": "info"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	src := backupIndexSource{objectSizes: make(map[string]int64)}
	total, err := scanBackupSize(t.Context(), root.FS(), src.objectSizes)
	if err != nil || total != 16 || len(src.objectSizes) != 1 {
		t.Fatalf("total=%d cache=%v err=%v", total, src.objectSizes, err)
	}
	if size, ok := src.objectSizes[id]; !ok || size != 0 {
		t.Fatal("missing zero-byte object")
	}
	if size, err := src.backupObjectSize(root, flat); err != nil || size != 3 {
		t.Fatalf("flat fallback: %d %v", size, err)
	}
	if size, err := src.backupObjectSize(root, strings.ToUpper(id)); err != nil || size != 0 {
		t.Fatalf("sharded lookup: %d %v", size, err)
	}
}
