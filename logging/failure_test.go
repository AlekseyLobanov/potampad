package logging

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap/zapcore"
)

func TestFailureFieldsRedactPostgresDetails(t *testing.T) {
	const private = "private query value"
	for _, test := range []struct {
		code, want string
	}{{"23505", "23505"}, {"x:y,z", ""}, {private, ""}} {
		err := fmt.Errorf("transaction %s: %w", private, &pgconn.PgError{Code: test.code, Message: private, Detail: private})
		encoder := zapcore.NewMapObjectEncoder()
		for _, field := range FailureFields(err) {
			field.AddTo(encoder)
		}
		if encoder.Fields["reason"] != "postgres_error" {
			t.Fatalf("unexpected failure fields: %v", encoder.Fields)
		}
		if code, _ := encoder.Fields["sqlstate"].(string); code != test.want {
			t.Fatalf("logged SQLSTATE %q, want %q", code, test.want)
		}
		for _, value := range encoder.Fields {
			if value == private {
				t.Fatal("failure fields include database error details")
			}
		}
	}
}
