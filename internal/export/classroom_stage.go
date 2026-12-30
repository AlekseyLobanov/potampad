package export

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	ClassroomArchiveLimit int64 = 2 * 1024 * 1024 * 1024
	archiveDirectoryMode        = 0o700
)

var (
	ErrArchiveBusy     = errors.New("archive_busy")
	ErrArchiveTooLarge = errors.New("archive_too_large")
	ErrArchiveStorage  = errors.New("archive_storage_unavailable")
)

// ClassroomStager owns one injected process-wide gate. Use the same instance for
// every group and individual artifact. No background work starts in its constructor.
type ClassroomStager struct {
	directory string
	gate      chan struct{}
	limit     int64
	mu        sync.Mutex
	active    *StagedClassroom
	running   atomic.Bool
}

func NewClassroomStager(directory string) *ClassroomStager {
	return &ClassroomStager{directory: directory, gate: make(chan struct{}, 1), limit: ClassroomArchiveLimit}
}

// Start cleans only reserved regular files in an exclusively owned directory.
func (s *ClassroomStager) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && !s.running.Load() {
		return ErrArchiveBusy
	}
	if s.running.Load() {
		return nil
	}
	if err := os.MkdirAll(s.directory, archiveDirectoryMode); err != nil {
		return fmt.Errorf("create archive directory: %w", errors.Join(ErrArchiveStorage, err))
	}
	info, err := os.Lstat(s.directory)
	if err != nil {
		return fmt.Errorf("inspect archive directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm() != archiveDirectoryMode {
		return fmt.Errorf("unsafe archive directory: %w", ErrArchiveStorage)
	}
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return fmt.Errorf("scan archive directory: %w", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "potampad-export-") && entry.Type().IsRegular() {
			if err = os.Remove(filepath.Join(s.directory, entry.Name())); err != nil {
				return fmt.Errorf("clean stale archive: %w", err)
			}
		}
	}
	s.running.Store(true)
	return nil
}

// Stop cancels and closes the owned artifact; Build observes cancellation on writes.
func (s *ClassroomStager) Stop() error {
	s.mu.Lock()
	s.running.Store(false)
	active := s.active
	s.mu.Unlock()
	if active != nil {
		active.cancel()
		<-active.built
		return active.Close()
	}
	return nil
}

type StagedClassroom struct {
	file   *os.File
	owner  *ClassroomStager
	check  func() error
	cancel context.CancelFunc
	once   sync.Once
	err    error
	size   int64
	built  chan struct{}
}

func (s *ClassroomStager) Build(ctx context.Context, write func(io.Writer) error) (*StagedClassroom, error) {
	if write == nil {
		return nil, fmt.Errorf("missing artifact producer: %w", ErrArchiveStorage)
	}
	return s.BuildContext(ctx, func(_ context.Context, dst io.Writer) error { return write(dst) })
}

// BuildContext propagates lifecycle cancellation into database snapshot producers.
func (s *ClassroomStager) BuildContext(ctx context.Context, write func(context.Context, io.Writer) error) (*StagedClassroom, error) {
	if write == nil {
		return nil, fmt.Errorf("missing artifact producer: %w", ErrArchiveStorage)
	}
	select {
	case s.gate <- struct{}{}:
	default:
		return nil, ErrArchiveBusy
	}
	s.mu.Lock()
	if !s.running.Load() {
		s.mu.Unlock()
		<-s.gate
		return nil, fmt.Errorf("archive stager stopped: %w", ErrArchiveStorage)
	}
	file, err := os.CreateTemp(s.directory, "potampad-export-")
	if err != nil {
		s.mu.Unlock()
		<-s.gate
		return nil, fmt.Errorf("create temporary archive: %w", errors.Join(ErrArchiveStorage, err))
	}
	stageCtx, cancel := context.WithCancel(ctx)
	artifact := &StagedClassroom{file: file, owner: s, check: stageCtx.Err, cancel: cancel, built: make(chan struct{})}
	s.active = artifact
	s.mu.Unlock()
	defer close(artifact.built)
	writer := &archiveLimitWriter{check: stageCtx.Err, dst: file, remaining: s.limit}
	if err = write(stageCtx, writer); err == nil {
		err = errors.Join(writer.failure, stageCtx.Err())
	}
	if err == nil {
		artifact.size = s.limit - writer.remaining
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("stage classroom artifact: %w", err), artifact.Close())
	}
	return artifact, nil
}

func (a *StagedClassroom) Size() int64 { return a.size }
func (a *StagedClassroom) Read(p []byte) (int, error) {
	if err := a.check(); err != nil {
		return 0, fmt.Errorf("artifact context: %w", err)
	}
	n, err := a.file.Read(p)
	if err != nil && err != io.EOF {
		return n, fmt.Errorf("read staged artifact: %w", err)
	}
	if err == io.EOF {
		return n, io.EOF
	}
	return n, nil
}

func (a *StagedClassroom) Close() error {
	a.once.Do(func() {
		a.cancel()
		a.err = errors.Join(a.file.Close(), os.Remove(a.file.Name()))
		a.owner.mu.Lock()
		a.owner.active = nil
		a.owner.mu.Unlock()
		<-a.owner.gate
	})
	if a.err != nil {
		return fmt.Errorf("remove staged artifact: %w", a.err)
	}
	return nil
}

type archiveLimitWriter struct {
	check     func() error
	dst       io.Writer
	remaining int64
	failure   error
}

func (w *archiveLimitWriter) Write(p []byte) (int, error) {
	if w.failure != nil {
		return 0, w.failure
	}
	n, err := w.write(p)
	w.failure = err
	return n, err
}

func (w *archiveLimitWriter) write(p []byte) (int, error) {
	if err := w.check(); err != nil {
		return 0, fmt.Errorf("artifact context: %w", err)
	}
	if int64(len(p)) > w.remaining {
		return 0, ErrArchiveTooLarge
	}
	n, err := w.dst.Write(p)
	w.remaining -= int64(n)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return n, fmt.Errorf("write temporary archive: %w", errors.Join(ErrArchiveStorage, err))
	}
	return n, nil
}

// Ready reports lifecycle readiness; a busy shared gate remains available.
func (s *ClassroomStager) Ready() bool { return s.running.Load() }

// ReadyFlag exposes the lifecycle state for lock-free observation. Only the
// stager writes this flag. Consumers must use Load.
func (s *ClassroomStager) ReadyFlag() *atomic.Bool { return &s.running }

// Validate distinguishes a live request from an artifact canceled by service stop.
func (a *StagedClassroom) Validate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("artifact request canceled: %w", err)
	}
	if a.check() != nil {
		return fmt.Errorf("staged artifact stopped: %w", ErrArchiveStorage)
	}
	return nil
}
