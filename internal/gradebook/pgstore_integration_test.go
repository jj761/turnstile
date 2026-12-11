//go:build integration

package gradebook

import (
	"context"
	"os"
	"testing"
)

func TestPGStoreLiveRankIntegration(t *testing.T) {
	dsn := os.Getenv("GB_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://gradebook:dev-postgres-password@localhost:5432/gradebook?sslmode=disable"
	}
	ctx := context.Background()
	st, err := NewPGStore(ctx, dsn, 5)
	if err != nil {
		t.Fatalf("NewPGStore: %v", err)
	}
	defer st.Close()

	stu, err := st.GetStudentByRoll(ctx, "NIT2024-00001")
	if err != nil {
		t.Skipf("database not seeded yet: %v", err)
	}
	res, err := st.GetSemesterResult(ctx, stu.ID, 8, true)
	if err != nil {
		t.Fatalf("GetSemesterResult: %v", err)
	}
	if len(res.Marks) != coursesPerSem {
		t.Fatalf("expected %d marks, got %d", coursesPerSem, len(res.Marks))
	}
	if res.Rank < 1 || res.BatchSize < 1 {
		t.Fatalf("invalid rank/batch: %d/%d", res.Rank, res.BatchSize)
	}
}
