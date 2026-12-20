package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHistoryLockedRetry(t *testing.T) {
	for _, scenario := range []string{"clean", "rewrite", "extra", "full", "expired", "generic", "restart", "source"} {
		t.Run(scenario, func(t *testing.T) {
			a := historyTestApp(t)
			const payload = "aa/object"
			const extraFiles = 136
			var original, failed os.FileInfo
			var previous string
			attempt := 0
			a.backupCommand = func(ctx context.Context, _ string, args ...string) *execCmd {
				dir := filepath.Join(args[len(args)-1], "CONTROL")
				name := filepath.Join(dir, payload)
				attempt++
				switch attempt {
				case 1:
					writeHistoryBackup(t, dir, "finished", "v1")
					if err := os.Mkdir(filepath.Dir(name), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(name, []byte("original"), 0600); err != nil {
						t.Fatal(err)
					}
					if scenario == "clean" {
						for i := 0; i < extraFiles; i++ {
							if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("aa/%040x", i)), []byte("data"), 0600); err != nil {
								t.Fatal(err)
							}
						}
					}
					var err error
					original, err = os.Stat(name)
					if err != nil {
						t.Fatal(err)
					}
				case 2:
					previous = dir
					var err error
					failed, err = os.Stat(name)
					if err != nil || os.SameFile(original, failed) {
						t.Fatal("no independent work", err)
					}
					if err := os.WriteFile(filepath.Join(dir, "Info.plist"), []byte("interrupted"), 0600); err != nil {
						t.Fatal(err)
					}
					if scenario == "rewrite" {
						if err := os.WriteFile(name, []byte("modified"), 0600); err != nil {
							t.Fatal(err)
						}
						if err := os.Chtimes(name, failed.ModTime(), failed.ModTime()); err != nil {
							t.Fatal(err)
						}
					}
					if scenario == "extra" {
						if err := os.WriteFile(filepath.Join(dir, "aa/extra"), nil, 0600); err != nil {
							t.Fatal(err)
						}
					}
					if scenario == "generic" {
						return newExecCmd(ctx, "/bin/sh", "-c", "exit 1")
					}
					return newExecCmd(ctx, "/bin/sh", "-c", "echo 'ErrorCode 208: Device locked (MBErrorDomain/208)' >&2; exit 48")
				case 3, 4:
					if scenario == "full" {
						if !argsHas(args, "--full") {
							t.Fatal("forced full ignored")
						}
						if _, err := os.Stat(name); !os.IsNotExist(err) {
							t.Fatal("full seeded from retry")
						}
					} else {
						info, err := os.Stat(name)
						if err != nil || os.SameFile(info, original) {
							t.Fatal("bad retry source", err)
						}
						if scenario == "clean" && !os.SameFile(info, failed) {
							t.Error("copied unchanged file twice")
						}
						if data, err := os.ReadFile(name); err != nil || string(data) != "original" {
							t.Fatal("dirty payload", err)
						}
						if _, err := os.Stat(filepath.Join(dir, "aa/extra")); !os.IsNotExist(err) {
							t.Fatal("extra file survived")
						}
						if data, err := os.ReadFile(filepath.Join(dir, "Info.plist")); err != nil || string(data) == "interrupted" {
							t.Fatal("dirty metadata", err)
						}
					}
					if scenario == "clean" && attempt == 3 {
						return newExecCmd(ctx, "/bin/sh", "-c", "echo 'ErrorCode 208: Device locked (MBErrorDomain/208)' >&2; exit 48")
					}
					writeHistoryBackup(t, dir, "finished", "v2")
				}
				return newExecCmd(ctx, "/bin/sh", "-c", "echo 'Backup Successful.'")
			}
			if err := a.PerformBackup("CONTROL"); err != nil {
				t.Fatal(err)
			}
			locked, err := a.beginBackupJob("CONTROL", "", "", false)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.runBackupJob(locked); err == nil {
				t.Fatal("lock should fail")
			}
			if len(historyPoints(t, a)) != 1 {
				t.Fatal("published failed work")
			}
			if scenario == "generic" {
				if _, err := os.Stat(previous); !os.IsNotExist(err) {
					t.Fatal("generic failure retained")
				}
			}
			if locked.metrics.Cloned > 0 {
				t.Skip("filesystem has native clones")
			}
			if scenario == "source" {
				for id, point := range historyPoints(t, a) {
					lease, err := a.backupStorage.stores[point.StoreID].Acquire(id)
					if err != nil {
						t.Fatal(err)
					}
					defer lease.Close()
					path := filepath.Join(lease.Directory, payload)
					if err = os.Chtimes(path, time.Now(), time.Unix(1500000000, 0)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if scenario == "restart" {
				a.backupIndexManager().workers.Wait()
				if err = a.backupStorage.close(); err != nil {
					t.Fatal(err)
				}
				if err = a.recoverBackupStorage(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err = os.Stat(previous); !os.IsNotExist(err) {
					t.Fatal("restart left orphan")
				}
			}
			if scenario == "expired" {
				retry := a.backupStorage.takeRetry("CONTROL")
				if retry == nil {
					t.Fatal("missing retry")
				}
				a.backupStorage.keepRetry("CONTROL", retry, 0)
				end := time.Now().Add(5 * time.Second)
				for {
					if _, err = os.Stat(previous); os.IsNotExist(err) {
						break
					}
					if time.Now().After(end) {
						t.Fatal("retry not reclaimed")
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			mode := "auto"
			if scenario == "clean" {
				if err := a.PerformBackup("CONTROL"); err == nil || len(historyPoints(t, a)) != 1 {
					t.Fatal("second lock should fail without publishing")
				}
			}
			if scenario == "full" {
				mode = "full"
			}
			job, err := a.beginBackupJob("CONTROL", "", "", false, backupRequest{Mode: mode})
			if err != nil {
				t.Fatal(err)
			}
			if err = a.runBackupJob(job); err != nil {
				t.Fatal(err)
			}
			if (job.metrics.Reused != 0) != (scenario == "clean") || (scenario == "clean" && job.metrics.Reused != 8+extraFiles*4) {
				t.Fatal("incorrect reuse", job.metrics.Reused)
			}
			if len(historyPoints(t, a)) != 2 {
				t.Fatal("missing version")
			}
			if _, err = os.Stat(previous); !os.IsNotExist(err) {
				t.Fatal("orphaned retry")
			}
		})
	}
}
