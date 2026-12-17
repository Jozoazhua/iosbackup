package app

import (
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupOutputFiltersRedrawsAfterObserving(t *testing.T) {
	app := newApplication()
	app.startBackupProgress("PHONE", app.nowTime())
	var logs syncLogBuffer
	level, writer := currentLogLevel, log.Writer()
	log.SetOutput(&logs)
	currentLogLevel = logLevelInfo
	defer func() {
		log.SetOutput(writer)
		currentLogLevel = level
	}()

	frame := "\x1b[u\x1b[1A\x1b[2K\rBackup     [###.......]  30%\n" +
		"\x1b[2K\rReceiving  private/photo,001.jpg\n" +
		"\x1b[2K\r           [==>       ]  20.0%   2 MB / 10 MB\n" +
		"\x1b[2K\rStatus     Receiving files\x1b[s"
	input := "Incremental backup mode.\n" + strings.Repeat(frame, 200) +
		"\nSending file private/manifest\r[>   ] 0.0%\nStatus Moving 12 files\nStatus Removing 1 file\nStatus\n" +
		"Copying 'private/from' to 'private/to'\n*** Waiting for passcode to be entered on the device ***\n" +
		"Backup [##########] 100%\rBackup [##########] 100%\nReceived 200 files from device.\nBackup Successful.\n"
	app.readBackupOutput("PHONE", "test-session", strings.NewReader(input), "STDOUT")
	assertBackupProgressState(t, app, "PHONE", backupProgressRunning, "sending", float64Ptr(100), float64Ptr(20))
	app.readBackupOutput("PHONE", "test-session", strings.NewReader("Status ERROR: disk 99% full\rErrorCode 208: Device locked\n"), "STDERR")
	out := logs.String()
	for _, want := range []string{"Incremental backup mode.", "event=backup.progress percent=30", "event=backup.progress percent=100", "Waiting for passcode", "Received 200 files", "Backup Successful.", "ERROR: disk 99% full", "ErrorCode 208"} {
		if strings.Count(out, want) != 1 {
			t.Errorf("want one %q, got %d", want, strings.Count(out, want))
		}
	}
	if strings.Contains(out, "private/") || strings.Contains(out, "\x1b") || strings.Count(out, "[session=test-session]") != 8 {
		t.Fatalf("unexpected tool output, %d log lines", strings.Count(out, "\n"))
	}
}

func TestBackupOutputProgressSampling(t *testing.T) {
	var output backupOutputLog
	for _, sample := range []struct {
		seconds int
		percent string
		want    bool
	}{
		{0, "0", true}, {1, "10", false}, {29, "25", false}, {30, "35", true},
		{60, "35", false}, {61, "34", false}, {62, "90", true},
		{63, "100", true}, {64, "100", false},
	} {
		at := jobTestNow.Add(time.Duration(sample.seconds) * time.Second)
		msg := output.message("Backup [###] "+sample.percent+"%", at)
		if (msg != "") != sample.want {
			t.Errorf("at %ds with %s%%: got %q", sample.seconds, sample.percent, msg)
		}
	}
}

func TestBackupJobsSampleTransferChatter(t *testing.T) {
	s := openJobTestStore(t, filepath.Join(t.TempDir(), "records"), defaultBackupJobLimits())
	job := jobFixture(1)
	s.start(job)
	at := job.StartedAt
	s.activity(job.ID, backupProgressUpdate{Phase: "receiving"}, at)
	for i := 1; i < 300; i++ {
		phase := []string{"waiting_device", "receiving", "sending"}[i%3]
		now := at.Add(time.Duration(i) * 100 * time.Millisecond)
		s.activity(job.ID, backupProgressUpdate{Phase: phase, LastActivityAt: now}, now)
	}
	latest := at.Add(30 * time.Second)
	s.activity(job.ID, backupProgressUpdate{OverallPercent: float64Ptr(60), LastActivityAt: latest}, latest)
	s.activity(job.ID, backupProgressUpdate{Phase: "waiting_authorization"}, latest.Add(time.Second))
	s.finish(job.ID, backupStateFailed, "device_locked", latest.Add(2*time.Second))
	summary, events, _ := s.events(job.ID, 0, 1000)
	if len(events) != 5 || !summary.LastActivityAt.Equal(latest) || summary.Dropped != 0 {
		t.Fatalf("events=%d last=%s dropped=%d", len(events), summary.LastActivityAt, summary.Dropped)
	}
	if events[1].Phase != "receiving" || events[2].Percent == nil || *events[2].Percent != 60 || events[3].Phase != "waiting_authorization" || events[4].Code != backupStateFailed {
		t.Fatalf("missing key events: %+v", events)
	}
}
