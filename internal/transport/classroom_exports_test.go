package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/export"

	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

type classroomDeliveryFixture struct {
	info    storage.ClassroomArtifactInfo
	body    string
	closed  bool
	openErr error
}

func (f *classroomDeliveryFixture) Info() storage.ClassroomArtifactInfo { return f.info }
func (f *classroomDeliveryFixture) Open(context.Context) (io.ReadCloser, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	return io.NopCloser(strings.NewReader(f.body)), nil
}
func (f *classroomDeliveryFixture) Close() error { f.closed = true; return nil }

func TestClassroomExportHTTPHeaders(t *testing.T) {
	fixture := &classroomDeliveryFixture{info: storage.ClassroomArtifactInfo{Filename: "potampad-group-11111111-1111-4111-8111-111111111111.zip", ContentType: "application/zip", Size: 3, AsOf: time.Date(2026, 12, 23, 1, 2, 3, 123456000, time.UTC)}, body: "zip"}
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	ctx.Params = gin.Params{{Key: "id", Value: "11111111-1111-4111-8111-111111111111"}}
	ctx.Request = ctx.Request.WithContext(context.WithValue(ctx.Request.Context(), managementAuthKey{}, managementAuth{Principal: storage.Principal{Kind: storage.PrincipalAdmin}}))
	prepared := false
	authorized := false
	component := newClassroomExportsHTTP(func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error) {
		if recorder.Body.Len() != 0 || recorder.Header().Get("Content-Type") != "" {
			t.Fatal("headers before staging")
		}
		prepared = true
		return fixture, nil
	}, func(*gin.Context, storage.Principal) error {
		if !prepared || recorder.Header().Get("Content-Length") != "" {
			t.Fatal("success headers before authority")
		}
		authorized = true
		return nil
	}, zap.NewNop())
	component.Group(ctx)
	if !authorized || !fixture.closed || recorder.Code != 200 || recorder.Body.String() != "zip" {
		t.Fatalf("%d %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("X-PotamPad-Is-Final") != "false" || recorder.Header().Get("Content-Length") != "3" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(recorder.Header())
	}
}

func classroomHTTPContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	ctx.Params = gin.Params{{Key: "id", Value: "11111111-1111-4111-8111-111111111111"}, {Key: "kind", Value: "final"}}
	ctx.Request = ctx.Request.WithContext(context.WithValue(ctx.Request.Context(), managementAuthKey{}, managementAuth{Principal: storage.Principal{Kind: storage.PrincipalAdmin}}))
	return ctx, recorder
}

func classroomHTTPFixture() *classroomDeliveryFixture {
	return &classroomDeliveryFixture{info: storage.ClassroomArtifactInfo{Filename: "potampad-room-11111111-1111-4111-8111-111111111111-final.py", ContentType: "text/plain; charset=utf-8", Size: 3, AsOf: time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC), Revision: 5, EventSeq: 9, ReviewSeq: 4, MetadataVersion: 2}, body: "abc"}
}

func TestClassroomExportHTTPDisposition(t *testing.T) {
	ctx, recorder := classroomHTTPContext(t)
	fixture := classroomHTTPFixture()
	component := newClassroomExportsHTTP(func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error) {
		return fixture, nil
	}, func(*gin.Context, storage.Principal) error { return nil }, zap.NewNop())
	component.Room(ctx)
	if recorder.Header().Get("Content-Disposition") != "attachment; filename=\""+fixture.info.Filename+"\"" {
		t.Fatal(recorder.Header())
	}
	if recorder.Header().Get("X-PotamPad-Revision") != "5" || recorder.Header().Get("X-PotamPad-Event-Seq") != "9" || recorder.Header().Get("X-PotamPad-Review-Seq") != "4" || recorder.Header().Get("X-PotamPad-Metadata-Version") != "2" {
		t.Fatal(recorder.Header())
	}
}

func TestClassroomExportHTTPErrors(t *testing.T) {
	for _, test := range []struct {
		err    error
		status int
		code   string
	}{
		{export.ErrArchiveBusy, 503, "archive_busy"}, {export.ErrArchiveTooLarge, 413, "archive_too_large"}, {export.ErrArchiveStorage, 507, "archive_storage_unavailable"}, {storage.ErrArtifactNotFound, 404, "artifact_not_found"}, {storage.ErrArtifactUnavailable, 409, "artifact_unavailable"}, {storage.ErrGroupNotFound, 404, "group_not_found"}, {storage.ErrRoomNotFound, 404, "room_not_found"}, {access.ErrAPIRequired, 401, "invalid_token"}, {admin.ErrSessionRequired, 401, "admin_session_required"}, {io.ErrUnexpectedEOF, 500, "internal_error"},
	} {
		t.Run(test.code, func(t *testing.T) {
			ctx, recorder := classroomHTTPContext(t)
			component := newClassroomExportsHTTP(func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error) {
				return nil, fmt.Errorf("DO_NOT_DISCLOSE: %w", test.err)
			}, func(*gin.Context, storage.Principal) error { return nil }, zap.NewNop())
			component.Group(ctx)
			var envelope errorEnvelope
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != test.status || envelope.Error.Code != test.code || strings.Contains(recorder.Body.String(), "DO_NOT_DISCLOSE") || recorder.Header().Get("Content-Disposition") != "" {
				t.Fatal(recorder.Code, recorder.Body.String(), recorder.Header())
			}
			if test.status == 503 && recorder.Header().Get("Retry-After") != "1" {
				t.Fatal(recorder.Header())
			}
		})
	}
}

func TestClassroomExportHTTPFinalAuthorization(t *testing.T) {
	for _, stage := range []string{"open", "authority", "cancel"} {
		t.Run(stage, func(t *testing.T) {
			ctx, recorder := classroomHTTPContext(t)
			fixture := classroomHTTPFixture()
			if stage == "open" {
				fixture.openErr = storage.ErrGroupNotFound
			}
			component := newClassroomExportsHTTP(func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error) {
				return fixture, nil
			}, func(*gin.Context, storage.Principal) error {
				if stage == "cancel" {
					cancelCtx, cancel := context.WithCancel(ctx.Request.Context())
					cancel()
					ctx.Request = ctx.Request.WithContext(cancelCtx)
					return context.Canceled
				}
				return admin.ErrSessionRequired
			}, zap.NewNop())
			component.Room(ctx)
			if !fixture.closed || recorder.Header().Get("Content-Disposition") != "" || strings.Contains(recorder.Body.String(), "abc") {
				t.Fatal(recorder.Body.String(), recorder.Header())
			}
		})
	}
}

type classroomBrokenWriter struct {
	header  http.Header
	body    strings.Builder
	fixture *classroomDeliveryFixture
}

func (w *classroomBrokenWriter) Header() http.Header { return w.header }
func (w *classroomBrokenWriter) WriteHeader(int)     {}
func (w *classroomBrokenWriter) Write(p []byte) (int, error) {
	if w.fixture.closed {
		return 0, errors.ErrUnsupported
	}
	if len(p) > 0 {
		_ = w.body.WriteByte(p[0])
		return 1, io.ErrClosedPipe
	}
	return 0, nil
}

func TestClassroomExportHTTPPartialDelivery(t *testing.T) {
	fixture := classroomHTTPFixture()
	writer := &classroomBrokenWriter{header: http.Header{}, fixture: fixture}
	ctx, _ := gin.CreateTestContext(writer)
	base, _ := classroomHTTPContext(t)
	ctx.Request = base.Request
	ctx.Params = base.Params
	component := newClassroomExportsHTTP(func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error) {
		return fixture, nil
	}, func(*gin.Context, storage.Principal) error { return nil }, zap.NewNop())
	component.Room(ctx)
	if writer.body.String() != "a" || !fixture.closed {
		t.Fatal(writer.body.String(), fixture.closed)
	}
}

func TestClassroomExportHTTPFailClosed(t *testing.T) {
	ctx, recorder := classroomHTTPContext(t)
	prepared := false
	component := newClassroomExportsHTTP(func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error) {
		prepared = true
		return classroomHTTPFixture(), nil
	}, nil, zap.NewNop())
	component.Group(ctx)
	if prepared || recorder.Code != 500 {
		t.Fatal(prepared, recorder.Code)
	}
	ctx, recorder = classroomHTTPContext(t)
	fixture := classroomHTTPFixture()
	fixture.info.Size = -1
	component = newClassroomExportsHTTP(func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error) {
		return fixture, nil
	}, func(*gin.Context, storage.Principal) error { return nil }, zap.NewNop())
	component.Room(ctx)
	if recorder.Code != 500 || !fixture.closed || recorder.Header().Get("Content-Disposition") != "" {
		t.Fatal(recorder.Code, recorder.Header())
	}
}

type classroomStoppedFixture struct {
	*export.StagedClassroom
	info storage.ClassroomArtifactInfo
}

func (f classroomStoppedFixture) Info() storage.ClassroomArtifactInfo { return f.info }
func (f classroomStoppedFixture) Open(context.Context) (io.ReadCloser, error) {
	return f.StagedClassroom, nil
}

func (f classroomStoppedFixture) Validate(ctx context.Context) error {
	if err := f.StagedClassroom.Validate(ctx); err != nil {
		return fmt.Errorf("validate real staged fixture: %w", err)
	}
	return nil
}

func TestClassroomExportHTTPServiceStop(t *testing.T) {
	for _, phase := range []string{"producer", "authority", "empty"} {
		t.Run(phase, func(t *testing.T) { checkClassroomHTTPServiceStop(t, phase) })
	}
}

func checkClassroomHTTPServiceStop(t *testing.T, phase string) {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "exports")
	stage := export.NewClassroomStager(directory)
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	}()
	stopped := make(chan error, 1)
	prepare := func(ctx context.Context, _ storage.Principal, _, _ string) (classroomHTTPArtifact, error) {
		body := "abc"
		if phase == "empty" {
			body = ""
		}
		artifact, err := stage.BuildContext(ctx, func(child context.Context, dst io.Writer) error {
			if phase == "producer" {
				go func() { stopped <- stage.Stop() }()
				<-child.Done()
				return fmt.Errorf("producer stopped: %w", child.Err())
			}
			_, err := io.WriteString(dst, body)
			if err != nil {
				return fmt.Errorf("write fixture: %w", err)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("stage stop fixture: %w", err)
		}
		info := classroomHTTPFixture().info
		info.Filename = strings.Replace(info.Filename, "final.py", "prelude.py", 1)
		info.Size = int64(len(body))
		return classroomStoppedFixture{artifact, info}, nil
	}
	component := newClassroomExportsHTTP(prepare, func(*gin.Context, storage.Principal) error {
		if phase == "authority" {
			return stage.Stop()
		}
		return nil
	}, zap.NewNop())
	router := gin.New()
	router.GET("/:id/:kind", component.Room)
	ctx, _ := classroomHTTPContext(t)
	req := ctx.Request
	req.URL.Path = "/11111111-1111-4111-8111-111111111111/prelude"
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	if phase == "producer" {
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
	}
	if req.Context().Err() != nil {
		t.Fatal("client context was canceled")
	}
	if phase == "empty" {
		if recorder.Code != 200 || recorder.Body.Len() != 0 || recorder.Header().Get("Content-Length") != "0" {
			t.Fatal(recorder.Code, recorder.Header())
		}
	} else if recorder.Code != 507 || recorder.Header().Get("Content-Disposition") != "" {
		t.Fatal(recorder.Code, recorder.Body.String(), recorder.Header())
	}
	checkClassroomStageReleased(t, stage, directory)
}

func checkClassroomStageReleased(t *testing.T, stage *export.ClassroomStager, directory string) {
	t.Helper()
	files, err := os.ReadDir(directory)
	if err != nil || len(files) != 0 {
		t.Fatal("stopped or delivered artifact retained file", files, err)
	}
	if err = stage.Start(); err != nil {
		t.Fatal(err)
	}
	next, err := stage.Build(t.Context(), func(io.Writer) error { return nil })
	if err != nil {
		t.Fatal("artifact retained global slot", err)
	}
	if err = next.Close(); err != nil {
		t.Fatal(err)
	}
}

func (f *classroomDeliveryFixture) Validate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("fixture request: %w", err)
	}
	return nil
}
