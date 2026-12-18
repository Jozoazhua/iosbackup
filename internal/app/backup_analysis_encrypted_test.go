package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"iosbackup/internal/i18n"
)

func encryptedAnalysisFixture(t *testing.T, dir string, plain []byte) {
	t.Helper()
	bag := testBackupKeybag("密码=secret", 10, true)
	key := bytes.Repeat([]byte{42}, 32)
	wrapped := append(binary.LittleEndian.AppendUint32(nil, 1), testWrappedKey(bytes.Repeat([]byte{11}, 32), key)...)
	plist := fmt.Sprintf("<plist><dict><key>IsEncrypted</key><true/><key>BackupKeyBag</key><data>%s</data><key>ManifestKey</key><data>%s</data></dict></plist>", base64.StdEncoding.EncodeToString(bag), base64.StdEncoding.EncodeToString(wrapped))
	writeIndexFixture(t, dir, "Manifest.plist", plist)
	block, _ := aes.NewCipher(key)
	encrypted := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(encrypted, plain)
	writeIndexFixture(t, dir, "Manifest.db", string(encrypted))
	writeIndexFixture(t, dir, strings.Repeat("a", 40), strings.Repeat("x", 32))
}

func TestEncryptedAnalysis(t *testing.T) {
	app, m, src := indexCoordinatorTestApp(t)
	secrets, err := newAESSecretStore(testKey32(), filepath.Join(app.paths.ConfigsRoot, "secrets.enc"))
	if err != nil {
		t.Fatal(err)
	}
	app.secretStore = secrets
	plain := make([]byte, 512)
	copy(plain, "SQLite format 3\x00")
	binary.BigEndian.PutUint16(plain[16:], 512)
	if binaryPath := os.Getenv("IOSBK_TEST_SQLITE3"); binaryPath != "" {
		db := filepath.Join(t.TempDir(), "test.db")
		if err := newExecCmd(t.Context(), binaryPath, db, `CREATE TABLE Files(fileID TEXT,domain TEXT,relativePath TEXT,flags INTEGER); INSERT INTO Files VALUES('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','AppDomain-private.app','private.mov',1);`).Run(); err != nil {
			t.Fatal(err)
		}
		plain, err = os.ReadFile(db)
		if err != nil {
			t.Fatal(err)
		}
	}
	encryptedAnalysisFixture(t, src.Directory, append(plain, bytes.Repeat([]byte{16}, 16)...))
	src, err = app.resolveBackupIndexSource(t.Context(), src.UDID)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	app.manifestRows = func(ctx context.Context, p string, emit func(backupManifestRow) error) error {
		calls++
		data, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(data, plain) {
			return fmt.Errorf("wrong decrypted data: %v", err)
		}
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm() != 0600 {
			return fmt.Errorf("unsafe temporary manifest")
		}
		if binaryPath := os.Getenv("IOSBK_TEST_SQLITE3"); binaryPath != "" {
			return streamBackupManifestRowsCommand(ctx, binaryPath, p, emit)
		}
		return emit(backupManifestRow{FileID: strings.Repeat("a", 40), Domain: "AppDomain-private.app", RelativePath: "private.mov", Flags: 1})
	}
	refresh := func() backupIndexSnapshot {
		t.Helper()
		m.request(src, true)
		waitIndexJob(t, m, src.UDID)
		got, err := m.snapshot(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, tc := range []struct{ password, code string }{{"", i18n.BackupPasswordMissing}, {"wrong", i18n.BackupPasswordIncorrect}, {"密码=secret", ""}} {
		if tc.password != "" {
			if err := secrets.SetBackupPassword(src.UDID, tc.password); err != nil {
				t.Fatal(err)
			}
		}
		got := refresh()
		if got.FileList.CSVAvailable || got.FileList.Complete || got.Refresh.MessageCode != tc.code {
			t.Fatalf("unexpected refresh %+v list=%+v", got.Refresh, got.FileList)
		}
		if tc.code != "" {
			if got.EncryptedAnalysis != nil || calls != 0 {
				t.Fatal("exposed data without a usable password")
			}
			continue
		}
		a := got.EncryptedAnalysis
		group := got.AnalysisGroups["AppDomain-private.app"]
		if len(group.Files) != 1 || group.Files[0].Path != "private.mov" {
			t.Fatal("missing encrypted app drilldown")
		}
		if got.Refresh.State != "idle" || a == nil || a.Files != 1 || a.Bytes != 32 || a.Categories[0].Name != "videos" || a.Apps[0].Name != "AppDomain-private.app" || a.Largest[0].Path != "private.mov" {
			t.Fatalf("analysis=%+v refresh=%+v", a, got.Refresh)
		}
		raw, _ := json.Marshal(got)
		if bytes.Contains(raw, []byte("secret")) {
			t.Fatal("password exposed")
		}
	}
	// Both decrypted manifests must coexist until their respective streams finish.
	rows := m.diffRows(t.Context(), src, nil, true)
	diff, err := mergeBackupDiff(t.Context(), rows, rows, false)
	if err != nil || diff.Unknown != 1 || diff.Before != 32 || diff.After != 32 {
		t.Fatalf("encrypted diff %+v %v", diff, err)
	}
	changed := src
	changed.Fingerprint = "changed"
	if got, _ := m.snapshot(changed, nil); got.EncryptedAnalysis != nil || got.AnalysisGroups != nil {
		t.Fatal("analysis leaked across backups")
	}
	app.manifestRows = func(context.Context, string, func(backupManifestRow) error) error { return errBackupIndexCorrupt }
	if got := refresh(); got.EncryptedAnalysis != nil || got.Refresh.State != "failed" {
		t.Fatal("failed read exposed old analysis")
	}
	if err := filepath.WalkDir(m.store.root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if strings.HasPrefix(d.Name(), ".staging-") || bytes.Contains(data, []byte("private.mov")) || bytes.Contains(data, []byte("secret")) || bytes.Contains(data, plain) {
			return fmt.Errorf("plaintext retained %s", d.Name())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func encryptedHistoryApp(t *testing.T) *application {
	t.Helper()
	app := historyTestApp(t)
	installKeybagTestPassword(t, app, "密码=secret")
	app.cmdRunner = (&mockRunner{}).run
	if err := app.SetBackupEncryption(t.Context(), "CONTROL", true, "密码=secret"); err != nil {
		t.Fatal(err)
	}
	app.backupCommand = func(ctx context.Context, _ string, args ...string) *execCmd {
		dir := filepath.Join(args[len(args)-1], "CONTROL")
		writeHistoryBackup(t, dir, "finished", "payload")
		plain := make([]byte, 512)
		copy(plain, "SQLite format 3\x00")
		binary.BigEndian.PutUint16(plain[16:], 512)
		encryptedAnalysisFixture(t, dir, plain)
		return newExecCmd(ctx, "/bin/sh", "-c", "printf 'Backup Successful.\\n'")
	}
	app.manifestRows = func(ctx context.Context, p string, emit func(backupManifestRow) error) error {
		return emit(backupManifestRow{FileID: strings.Repeat("a", 40), Domain: "HomeDomain", RelativePath: "Library/SMS/sms.db", Flags: 1})
	}
	return app
}

func TestDiffCacheRequiresGenerationPassword(t *testing.T) {
	app := encryptedHistoryApp(t)
	m := app.backupIndexManager()
	var q diffRequest
	for range 2 {
		if err := app.PerformBackup("CONTROL"); err != nil {
			t.Fatal(err)
		}
		m.workers.Wait()
		st, err := app.backupStorage.deviceState("CONTROL")
		if err != nil {
			t.Fatal(err)
		}
		q.From, q.To = q.To, st.LatestPoint
	}
	if _, err := m.compareHistory(t.Context(), "CONTROL", q, nil); err != nil {
		t.Fatal(err)
	}
	_, _, point, err := app.findHistoryPoint(q.To, "CONTROL")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.secretStore.DeleteSecret(credentialKey("CONTROL", point.Generation.CredentialRef)); err != nil {
		t.Fatal(err)
	}
	if d, err := m.compareHistory(t.Context(), "CONTROL", q, nil); d != nil || !errors.Is(err, errBackupIndexEncrypted) {
		t.Fatalf("cached result after password removal: %+v %v", d, err)
	}
}

func TestEncryptedAnalysisGenerationPassword(t *testing.T) {
	app := encryptedHistoryApp(t)
	if err := app.PerformBackup("CONTROL"); err != nil {
		t.Fatal(err)
	}
	waitIndexJob(t, app.backupIndexManager(), "CONTROL")
	if err := app.secretStore.SetBackupPassword("CONTROL", "different-device-password"); err != nil {
		t.Fatal(err)
	}
	src, err := app.resolveBackupIndexSource(t.Context(), "CONTROL")
	if err != nil {
		t.Fatal(err)
	}
	got, err := app.backupIndexManager().analyzeEncryptedBackup(t.Context(), src)
	if err != nil || got.Files != 1 || got.Categories[0].Name != "messages" {
		t.Fatalf("generation password: %v %+v", err, got)
	}
}

func TestDecryptBackupManifestBoundaries(t *testing.T) {
	var key [32]byte
	block, _ := aes.NewCipher(key[:])
	db := make([]byte, 512<<10)
	copy(db, "SQLite format 3\x00")
	binary.BigEndian.PutUint16(db[16:], 4096)
	encrypt := func(p []byte) []byte {
		out := make([]byte, len(p))
		cipher.NewCBCEncrypter(block, make([]byte, 16)).CryptBlocks(out, p)
		return out
	}
	var out bytes.Buffer
	padded := encrypt(append(db, bytes.Repeat([]byte{16}, 16)...))
	if err := decryptBackupManifest(t.Context(), bytes.NewReader(padded), int64(len(padded)), &out, &key); err != nil || !bytes.Equal(out.Bytes(), db) {
		t.Fatalf("multi-chunk read: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := decryptBackupManifest(ctx, bytes.NewReader(padded), int64(len(padded)), &out, &key); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{padded[:len(padded)-1], encrypt(append(db, make([]byte, 16)...)), make([]byte, 512)} {
		if err := decryptBackupManifest(t.Context(), bytes.NewReader(bad), int64(len(bad)), &out, &key); !errors.Is(err, errBackupIndexCorrupt) {
			t.Fatalf("accepted malformed manifest: %v", err)
		}
	}
}
