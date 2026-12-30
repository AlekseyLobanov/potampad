package export

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestClassroomStage(t *testing.T) {
	stage := NewClassroomStager(filepath.Join(t.TempDir(), "owned"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	stage.limit = 4
	artifact, err := stage.Build(context.Background(), func(w io.Writer) error {
		_, err := w.Write([]byte("1234"))
		if err != nil {
			return fmt.Errorf("fixture write: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = stage.Build(context.Background(), func(io.Writer) error { return nil }); !errors.Is(err, ErrArchiveBusy) {
		t.Fatal(err)
	}
	info, err := artifact.file.Stat()
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	if err = artifact.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = stage.Build(context.Background(), func(w io.Writer) error {
		_, err := w.Write([]byte("12345"))
		if err != nil {
			return fmt.Errorf("fixture write: %w", err)
		}
		return nil
	}); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(stage.directory)
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	if err = stage.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestClassroomStageLifecycle(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "owned")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"potampad-export-abandoned", "unrelated"} {
		if err := os.WriteFile(filepath.Join(directory, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stage := NewClassroomStager(directory)
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, "potampad-export-abandoned")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, "unrelated")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := stage.Build(ctx, func(w io.Writer) error {
		_, err := w.Write([]byte("x"))
		if err != nil {
			return fmt.Errorf("fixture: %w", err)
		}
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	artifact, err := stage.Build(context.Background(), func(w io.Writer) error {
		_, err := w.Write([]byte("hello"))
		if err != nil {
			return fmt.Errorf("fixture: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Size() != 5 {
		t.Fatal(artifact.Size())
	}
	body, err := io.ReadAll(artifact)
	if err != nil || string(body) != "hello" {
		t.Fatal(string(body), err)
	}
	if err = stage.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err = artifact.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err = artifact.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = stage.Build(context.Background(), func(io.Writer) error { return nil }); err == nil {
		t.Fatal("stopped stage accepted")
	}
}

func TestClassroomStageCompleteZIPLimit(t *testing.T) {
	stage := NewClassroomStager(filepath.Join(t.TempDir(), "owned"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	}()
	build := func(w io.Writer) error {
		return WriteClassroom(context.Background(), w, PackManifest{}, func(add func(string, io.Reader) error) error { return add("group.json", strings.NewReader("{}")) })
	}
	artifact, err := stage.Build(context.Background(), build)
	if err != nil {
		t.Fatal(err)
	}
	exact := artifact.Size()
	if err = artifact.Close(); err != nil {
		t.Fatal(err)
	}
	stage.limit = exact
	artifact, err = stage.Build(context.Background(), build)
	if err != nil {
		t.Fatal(err)
	}
	if err = artifact.Close(); err != nil {
		t.Fatal(err)
	}
	stage.limit = exact - 1
	if _, err = stage.Build(context.Background(), build); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatal(err)
	}
}

func TestClassroomIgnoredLimitFailure(t *testing.T) {
	stage := NewClassroomStager(filepath.Join(t.TempDir(), "owned"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	stage.limit = 1
	artifact, err := stage.Build(context.Background(), func(w io.Writer) error { _, _ = w.Write([]byte("overflow")); return nil })
	if artifact != nil {
		_ = artifact.Close()
	}
	if !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("ignored overflow accepted: %v", err)
	}
}

func TestClassroomStopWaitsForProducer(t *testing.T) {
	stage := NewClassroomStager(filepath.Join(t.TempDir(), "owned"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := stage.Build(context.Background(), func(io.Writer) error { close(entered); <-release; return nil })
		finished <- err
	}()
	<-entered
	stopped := make(chan error, 1)
	go func() { stopped <- stage.Stop() }()
	stage.mu.Lock()
	active := stage.active
	stage.mu.Unlock()
	for active.check() == nil {
		runtime.Gosched()
	}
	select {
	case err := <-stopped:
		t.Fatalf("Stop returned before producer: %v", err)
	default:
	}
	if _, err := stage.Build(context.Background(), func(io.Writer) error { return nil }); !errors.Is(err, ErrArchiveBusy) {
		t.Fatal(err)
	}
	close(release)
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

type brokenArchiveWriter struct{}

func (brokenArchiveWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestClassroomStickyWriteFailure(t *testing.T) {
	writer := archiveLimitWriter{check: func() error { return nil }, dst: brokenArchiveWriter{}, remaining: 100}
	_, first := writer.Write([]byte("x"))
	_, second := writer.Write(nil)
	if !errors.Is(first, io.ErrClosedPipe) || !errors.Is(second, io.ErrClosedPipe) {
		t.Fatal(first, second)
	}
}

func TestClassroomStagedFaultCleanup(t *testing.T) {
	for _, fault := range []func(io.Writer) error{
		func(w io.Writer) error {
			return WriteClassroom(context.Background(), w, PackManifest{}, func(add func(string, io.Reader) error) error { return add("x", brokenArchiveReader{}) })
		},
		func(w io.Writer) error {
			limited, ok := w.(*archiveLimitWriter)
			if !ok {
				return errors.ErrUnsupported
			}
			limited.dst = brokenArchiveWriter{}
			_, _ = w.Write([]byte("x"))
			return nil
		},
	} {
		stage := NewClassroomStager(filepath.Join(t.TempDir(), "owned"))
		if err := stage.Start(); err != nil {
			t.Fatal(err)
		}
		if artifact, err := stage.Build(context.Background(), fault); err == nil || artifact != nil {
			t.Fatal(artifact, err)
		}
		entries, err := os.ReadDir(stage.directory)
		if err != nil || len(entries) != 0 {
			t.Fatal(entries, err)
		}
		artifact, err := stage.Build(context.Background(), func(io.Writer) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if err = artifact.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClassroomRejectSymlinkDirectory(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := NewClassroomStager(link).Start(); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestClassroomStageContextCancellation(t *testing.T) {
	stage := NewClassroomStager(filepath.Join(t.TempDir(), "owned"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		_, err := stage.BuildContext(context.Background(), func(ctx context.Context, _ io.Writer) error {
			close(entered)
			<-ctx.Done()
			return fmt.Errorf("producer canceled: %w", ctx.Err())
		})
		finished <- err
	}()
	<-entered
	if err := stage.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if stage.Ready() {
		t.Fatal("stager ready after shutdown")
	}
}

func TestClassroomArtifactLifecycleValidation(t *testing.T) {
	stage := NewClassroomStager(filepath.Join(t.TempDir(), "owned"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	artifact, err := stage.Build(t.Context(), func(io.Writer) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err = artifact.Validate(t.Context()); err != nil {
		t.Fatal("valid empty artifact", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err = artifact.Validate(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err = stage.Stop(); err != nil {
		t.Fatal(err)
	}
	if err = artifact.Validate(t.Context()); !errors.Is(err, ErrArchiveStorage) || errors.Is(err, context.Canceled) {
		t.Fatal("service stop confused with request cancellation", err)
	}
}

func TestClassroomStageReadyWhileLifecycleLocked(t *testing.T) {
	stage := NewClassroomStager(filepath.Join(t.TempDir(), "owned"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stage.Stop() }()
	stage.mu.Lock()
	result := make(chan bool, 1)
	go func() { result <- stage.Ready() }()
	select {
	case ready := <-result:
		if !ready {
			t.Error("running staging must remain ready")
		}
	case <-time.After(100 * time.Millisecond):
		t.Error("Ready blocked behind staging filesystem mutex")
	}
	stage.mu.Unlock()
}
