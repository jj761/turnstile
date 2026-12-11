// Package gradebook implements the fragile results portal demo backend.
package gradebook

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned when a requested student or session does not exist.
var ErrNotFound = errors.New("not found")

// Student represents a student account in gradebook.
type Student struct {
	ID           int
	RollNo       string
	Name         string
	DOB          time.Time
	Program      string
	Batch        int
	PasswordHash string
}

// Course represents a course in the catalog.
type Course struct {
	ID      int
	Code    string
	Title   string
	Credits int
}

// MarkRow represents one course grade in a semester.
type MarkRow struct {
	CourseCode string
	Title      string
	Credits    int
	Semester   int
	Internal   int
	External   int
	GradePoint float64
}

// SemesterResult holds a student's marks, SGPA, CGPA, and class rank for one semester.
type SemesterResult struct {
	Student   Student
	Semester  int
	Marks     []MarkRow
	SGPA      float64
	CGPA      float64
	Rank      int
	BatchSize int
}

// Session represents a row in the sessions table.
type Session struct {
	ID        string
	StudentID *int
}

// PoolStats reports database connection pool usage.
type PoolStats struct {
	Acquired int32
	Waiting  int64
}

// Store abstracts persistence for the gradebook web handlers.
type Store interface {
	CreateSession(ctx context.Context, id string) error
	GetSession(ctx context.Context, id string) (Session, error)
	UpdateSessionStudent(ctx context.Context, id string, studentID int) error
	DeleteSession(ctx context.Context, id string) error
	GetStudentByRoll(ctx context.Context, rollNo string) (Student, error)
	GetSemesterResult(ctx context.Context, studentID, semester int, liveRank bool) (SemesterResult, error)
	GetMarksheet(ctx context.Context, studentID int, liveRank bool) ([]SemesterResult, error)
	ResetSessions(ctx context.Context) error
	PoolStats() PoolStats
}
