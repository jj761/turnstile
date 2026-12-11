package gradebook

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const (
	totalStudents   = 50000
	semestersCount  = 8
	coursesPerSem   = 6
	totalCourses    = semestersCount * coursesPerSem
	seedRNG         = 42
	defaultMinMarks = 45
)

var (
	programs = []string{
		"CSE-A", "CSE-B", "ECE-A", "ECE-B", "ME-A", "ME-B", "CE-A", "CE-B", "EE-A", "EE-B",
		"IT-A", "IT-B", "AI-A", "AI-B", "DS-A", "DS-B", "CHE-A", "CHE-B", "BIO-A", "BIO-B",
		"AE-A", "AE-B", "ROB-A", "ROB-B", "MET-A", "MET-B", "MIN-A", "MIN-B", "TEX-A", "TEX-B",
		"ARCH-A", "ARCH-B", "ENE-A", "ENE-B", "BME-A", "BME-B", "IPE-A", "IPE-B", "ICE-A", "ICE-B",
		"PHY-A", "PHY-B", "MATH-A", "MATH-B", "STAT-A", "STAT-B", "ECON-A", "ECON-B", "MGMT-A", "MGMT-B",
	}
	batches    = []int{2021, 2022, 2023, 2024}
	firstNames = []string{
		"Aarav", "Ananya", "Rohan", "Priya", "Vikram", "Sneha", "Karthik", "Meera",
		"Siddharth", "Divya", "Arjun", "Kavya", "Nikhil", "Pooja", "Rahul", "Neha",
		"Aditya", "Isha", "Varun", "Nandini", "Daniel", "Hannah", "Lucas", "Claire",
	}
	lastNames = []string{
		"Sharma", "Patel", "Nair", "Reddy", "Iyer", "Verma", "Menon", "Gupta",
		"Kulkarni", "Rao", "Das", "Bose", "Joshi", "Malhotra", "Mehta", "Kapoor",
		"Bennett", "Carter", "Hayes", "Foster", "Brooks", "Reed", "Parker", "Cole",
	}
)

// PGStore is a Postgres-backed Store using pgxpool.
type PGStore struct {
	pool       *pgxpool.Pool
	waitingCon atomic.Int64
}

// NewPGStore connects to Postgres, configures the pool size, and runs embedded migrations.
func NewPGStore(ctx context.Context, connString string, maxConns int32) (*PGStore, error) {
	cfg, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("parse db config: %w", err)
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect db: %w", err)
	}
	s := &PGStore{pool: pool}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying pgxpool.
func (s *PGStore) Close() {
	s.pool.Close()
}

func (s *PGStore) migrate(ctx context.Context) error {
	sqlBytes, err := migrationsFS.ReadFile("migrations/001_init.sql")
	if err != nil {
		return fmt.Errorf("read migration: %w", err)
	}
	if _, err := s.pool.Exec(ctx, string(sqlBytes)); err != nil {
		return fmt.Errorf("apply migration: %w", err)
	}
	return nil
}

func (s *PGStore) acquire(ctx context.Context) (*pgxpool.Conn, error) {
	s.waitingCon.Add(1)
	defer s.waitingCon.Add(-1)
	return s.pool.Acquire(ctx)
}

// PoolStats returns acquired and waiting connection counts.
func (s *PGStore) PoolStats() PoolStats {
	st := s.pool.Stat()
	return PoolStats{
		Acquired: st.AcquiredConns(),
		Waiting:  s.waitingCon.Load(),
	}
}

// CreateSession inserts a new anonymous session row.
func (s *PGStore) CreateSession(ctx context.Context, id string) error {
	conn, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `INSERT INTO sessions (id) VALUES ($1)`, id)
	return err
}

// GetSession returns the session for id or ErrNotFound.
func (s *PGStore) GetSession(ctx context.Context, id string) (Session, error) {
	conn, err := s.acquire(ctx)
	if err != nil {
		return Session{}, err
	}
	defer conn.Release()
	var sess Session
	err = conn.QueryRow(ctx, `SELECT id, student_id FROM sessions WHERE id = $1`, id).Scan(&sess.ID, &sess.StudentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	return sess, err
}

// UpdateSessionStudent attaches studentID to the session, creating the row if absent.
func (s *PGStore) UpdateSessionStudent(ctx context.Context, id string, studentID int) error {
	conn, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `
		INSERT INTO sessions (id, student_id, last_seen)
		VALUES ($1, $2, now())
		ON CONFLICT (id) DO UPDATE SET student_id = EXCLUDED.student_id, last_seen = now()
	`, id, studentID)
	return err
}

// DeleteSession removes a session row.
func (s *PGStore) DeleteSession(ctx context.Context, id string) error {
	conn, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, id)
	return err
}

// ResetSessions truncates the sessions table.
func (s *PGStore) ResetSessions(ctx context.Context) error {
	conn, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `TRUNCATE TABLE sessions`)
	return err
}

// GetStudentByRoll fetches a student by roll number.
func (s *PGStore) GetStudentByRoll(ctx context.Context, rollNo string) (Student, error) {
	conn, err := s.acquire(ctx)
	if err != nil {
		return Student{}, err
	}
	defer conn.Release()
	var st Student
	err = conn.QueryRow(ctx, `
		SELECT id, roll_no, name, dob, program, batch, password_hash
		FROM students
		WHERE roll_no = $1
	`, rollNo).Scan(&st.ID, &st.RollNo, &st.Name, &st.DOB, &st.Program, &st.Batch, &st.PasswordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return Student{}, ErrNotFound
	}
	return st, err
}

// GetSemesterResult loads marks, SGPA, CGPA, and live class rank for one student and semester.
func (s *PGStore) GetSemesterResult(ctx context.Context, studentID, semester int, liveRank bool) (SemesterResult, error) {
	conn, err := s.acquire(ctx)
	if err != nil {
		return SemesterResult{}, err
	}
	defer conn.Release()

	var res SemesterResult
	res.Semester = semester
	err = conn.QueryRow(ctx, `
		SELECT id, roll_no, name, dob, program, batch, password_hash
		FROM students
		WHERE id = $1
	`, studentID).Scan(
		&res.Student.ID, &res.Student.RollNo, &res.Student.Name, &res.Student.DOB,
		&res.Student.Program, &res.Student.Batch, &res.Student.PasswordHash,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return SemesterResult{}, ErrNotFound
	}
	if err != nil {
		return SemesterResult{}, err
	}

	rows, err := conn.Query(ctx, `
		SELECT c.code, c.title, c.credits, m.semester, m.internal, m.external, m.grade_point
		FROM marks m
		JOIN courses c ON c.id = m.course_id
		WHERE m.student_id = $1 AND m.semester = $2
		ORDER BY c.code
	`, studentID, semester)
	if err != nil {
		return SemesterResult{}, err
	}
	var semCredits int
	var semWeighted float64
	for rows.Next() {
		var mr MarkRow
		if err := rows.Scan(&mr.CourseCode, &mr.Title, &mr.Credits, &mr.Semester, &mr.Internal, &mr.External, &mr.GradePoint); err != nil {
			rows.Close()
			return SemesterResult{}, err
		}
		res.Marks = append(res.Marks, mr)
		semCredits += mr.Credits
		semWeighted += mr.GradePoint * float64(mr.Credits)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return SemesterResult{}, err
	}
	rows.Close()
	if semCredits > 0 {
		res.SGPA = semWeighted / float64(semCredits)
	}

	if liveRank {
		if err := conn.QueryRow(ctx, `
			SELECT COALESCE(SUM(m.grade_point * c.credits) / NULLIF(SUM(c.credits), 0), 0)
			FROM marks m
			JOIN courses c ON c.id = m.course_id
			WHERE m.student_id = $1
		`, studentID).Scan(&res.CGPA); err != nil {
			return SemesterResult{}, err
		}

		// Live class rank in the student's program & batch for this semester using a window function.
		err = conn.QueryRow(ctx, `
			WITH cohort AS (
				SELECT
					s.id,
					SUM(m.grade_point * c.credits) / NULLIF(SUM(c.credits), 0) AS sgpa
				FROM students s
				JOIN marks m ON m.student_id = s.id
				JOIN courses c ON c.id = m.course_id
				WHERE s.program = $2 AND s.batch = $3 AND m.semester = $4
				GROUP BY s.id
			),
			ranked AS (
				SELECT
					id,
					DENSE_RANK() OVER (ORDER BY sgpa DESC NULLS LAST) AS rnk,
					COUNT(*) OVER () AS cohort_size
				FROM cohort
			)
			SELECT rnk, cohort_size
			FROM ranked
			WHERE id = $1
		`, studentID, res.Student.Program, res.Student.Batch, semester).Scan(&res.Rank, &res.BatchSize)
		if err != nil {
			return SemesterResult{}, err
		}
	} else {
		err = conn.QueryRow(ctx, `
			SELECT COALESCE(SUM(m.grade_point * c.credits) / NULLIF(SUM(c.credits), 0), 0)
			FROM marks m
			JOIN courses c ON c.id = m.course_id
			WHERE m.student_id = $1
		`, studentID).Scan(&res.CGPA)
		if err != nil {
			return SemesterResult{}, err
		}
		res.Rank = 1
		res.BatchSize = 1
	}

	return res, nil
}

// GetMarksheet loads all 8 semesters with live per-semester class rank in one query pass.
func (s *PGStore) GetMarksheet(ctx context.Context, studentID int, liveRank bool) ([]SemesterResult, error) {
	conn, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()

	var stu Student
	err = conn.QueryRow(ctx, `
		SELECT id, roll_no, name, dob, program, batch, password_hash
		FROM students
		WHERE id = $1
	`, studentID).Scan(&stu.ID, &stu.RollNo, &stu.Name, &stu.DOB, &stu.Program, &stu.Batch, &stu.PasswordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	rows, err := conn.Query(ctx, `
		SELECT c.code, c.title, c.credits, m.semester, m.internal, m.external, m.grade_point
		FROM marks m
		JOIN courses c ON c.id = m.course_id
		WHERE m.student_id = $1
		ORDER BY m.semester, c.code
	`, studentID)
	if err != nil {
		return nil, err
	}

	bySem := make(map[int][]MarkRow, semestersCount)
	var totalCred int
	var totalWeighted float64
	for rows.Next() {
		var mr MarkRow
		if err := rows.Scan(&mr.CourseCode, &mr.Title, &mr.Credits, &mr.Semester, &mr.Internal, &mr.External, &mr.GradePoint); err != nil {
			rows.Close()
			return nil, err
		}
		bySem[mr.Semester] = append(bySem[mr.Semester], mr)
		totalCred += mr.Credits
		totalWeighted += mr.GradePoint * float64(mr.Credits)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	var cgpa float64
	if totalCred > 0 {
		cgpa = totalWeighted / float64(totalCred)
	}

	ranks := make(map[int]int, semestersCount)
	sizes := make(map[int]int, semestersCount)
	if liveRank {
		rRows, err := conn.Query(ctx, `
			WITH cohort AS (
				SELECT
					s.id,
					m.semester,
					SUM(m.grade_point * c.credits) / NULLIF(SUM(c.credits), 0) AS sgpa
				FROM students s
				JOIN marks m ON m.student_id = s.id
				JOIN courses c ON c.id = m.course_id
				WHERE s.program = $2 AND s.batch = $3
				GROUP BY s.id, m.semester
			),
			ranked AS (
				SELECT
					id,
					semester,
					DENSE_RANK() OVER (PARTITION BY semester ORDER BY sgpa DESC NULLS LAST) AS rnk,
					COUNT(*) OVER (PARTITION BY semester) AS cohort_size
				FROM cohort
			)
			SELECT semester, rnk, cohort_size
			FROM ranked
			WHERE id = $1
			ORDER BY semester
		`, studentID, stu.Program, stu.Batch)
		if err != nil {
			return nil, err
		}
		for rRows.Next() {
			var sem, rnk, sz int
			if err := rRows.Scan(&sem, &rnk, &sz); err != nil {
				rRows.Close()
				return nil, err
			}
			ranks[sem] = rnk
			sizes[sem] = sz
		}
		if err := rRows.Err(); err != nil {
			rRows.Close()
			return nil, err
		}
		rRows.Close()
	}

	out := make([]SemesterResult, 0, semestersCount)
	for sem := 1; sem <= semestersCount; sem++ {
		marks := bySem[sem]
		var sc int
		var sw float64
		for _, mr := range marks {
			sc += mr.Credits
			sw += mr.GradePoint * float64(mr.Credits)
		}
		var sgpa float64
		if sc > 0 {
			sgpa = sw / float64(sc)
		}
		rnk, sz := ranks[sem], sizes[sem]
		if !liveRank {
			rnk, sz = 1, 1
		}
		out = append(out, SemesterResult{
			Student:   stu,
			Semester:  sem,
			Marks:     marks,
			SGPA:      sgpa,
			CGPA:      cgpa,
			Rank:      rnk,
			BatchSize: sz,
		})
	}
	return out, nil
}

// Seed populates 50,000 students, 48 courses, and 2.4M marks idempotently.
func (s *PGStore) Seed(ctx context.Context, bcryptCost int, out io.Writer) error {
	var existing int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM students`).Scan(&existing); err != nil {
		return fmt.Errorf("count students: %w", err)
	}
	if existing >= totalStudents {
		if out != nil {
			_, _ = fmt.Fprintf(out, "already seeded (%d students), skipping\n", existing)
		}
		return nil
	}

	if out != nil {
		_, _ = fmt.Fprintf(out, "seeding %d courses and %d students (bcrypt cost %d)...\n", totalCourses, totalStudents, bcryptCost)
	}

	if _, err := s.pool.Exec(ctx, `TRUNCATE TABLE marks, sessions, courses, students RESTART IDENTITY CASCADE`); err != nil {
		return fmt.Errorf("truncate tables: %w", err)
	}

	// Seed 48 courses.
	courseRows := make([][]any, totalCourses)
	for i := range totalCourses {
		sem := (i / coursesPerSem) + 1
		num := (i % coursesPerSem) + 1
		code := fmt.Sprintf("NIT%d0%d", sem, num)
		title := fmt.Sprintf("Core Subject %d.%d", sem, num)
		credits := 3 + (i % 2)
		courseRows[i] = []any{code, title, credits}
	}
	if _, err := s.pool.CopyFrom(
		ctx,
		pgx.Identifier{"courses"},
		[]string{"code", "title", "credits"},
		pgx.CopyFromRows(courseRows),
	); err != nil {
		return fmt.Errorf("copy courses: %w", err)
	}

	// Generate 50,000 students deterministically and hash passwords in parallel.
	type studentRow struct {
		rollNo  string
		name    string
		dob     time.Time
		program string
		batch   int
		hash    string
	}
	students := make([]studentRow, totalStudents)
	rng := rand.New(rand.NewPCG(seedRNG, seedRNG^0x517cc1b727220a95)) //nolint:gosec // deterministic seed data
	for i := range totalStudents {
		roll := fmt.Sprintf("NIT2024-%05d", i+1)
		fn := firstNames[rng.IntN(len(firstNames))]
		ln := lastNames[rng.IntN(len(lastNames))]
		prog := programs[i%len(programs)]
		batch := batches[(i/len(programs))%len(batches)]
		dob := time.Date(batch-18, time.Month(1+rng.IntN(12)), 1+rng.IntN(28), 0, 0, 0, 0, time.UTC)
		students[i] = studentRow{
			rollNo:  roll,
			name:    fn + " " + ln,
			dob:     dob,
			program: prog,
			batch:   batch,
		}
	}

	workers := runtime.NumCPU()
	if workers < 1 {
		workers = 1
	}
	var nextIdx atomic.Int64
	var hashedCount atomic.Int64
	var hashErr error
	var errOnce sync.Once
	var wg sync.WaitGroup

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				idx := int(nextIdx.Add(1) - 1)
				if idx >= totalStudents {
					return
				}
				pw := "pass-" + students[idx].rollNo
				h, err := bcrypt.GenerateFromPassword([]byte(pw), bcryptCost)
				if err != nil {
					errOnce.Do(func() { hashErr = err })
					return
				}
				students[idx].hash = string(h)
				done := hashedCount.Add(1)
				if out != nil && done%5000 == 0 {
					_, _ = fmt.Fprintf(out, "hashed %d/%d passwords\n", done, totalStudents)
				}
			}
		}()
	}
	wg.Wait()
	if hashErr != nil {
		return fmt.Errorf("hash passwords: %w", hashErr)
	}

	stuCopy := make([][]any, totalStudents)
	for i, st := range students {
		stuCopy[i] = []any{st.rollNo, st.name, st.dob, st.program, st.batch, st.hash}
	}
	if _, err := s.pool.CopyFrom(
		ctx,
		pgx.Identifier{"students"},
		[]string{"roll_no", "name", "dob", "program", "batch", "password_hash"},
		pgx.CopyFromRows(stuCopy),
	); err != nil {
		return fmt.Errorf("copy students: %w", err)
	}

	if out != nil {
		_, _ = fmt.Fprintf(out, "inserting %d marks rows via CopyFrom...\n", totalStudents*totalCourses)
	}
	src := newMarksCopySource(totalStudents, semestersCount, coursesPerSem, seedRNG)
	n, err := s.pool.CopyFrom(
		ctx,
		pgx.Identifier{"marks"},
		[]string{"student_id", "course_id", "semester", "internal", "external", "grade_point"},
		src,
	)
	if err != nil {
		return fmt.Errorf("copy marks: %w", err)
	}
	if out != nil {
		_, _ = fmt.Fprintf(out, "seed complete: %d students, %d courses, %d marks\n", totalStudents, totalCourses, n)
	}
	_, _ = s.pool.Exec(ctx, `ANALYZE students; ANALYZE courses; ANALYZE marks`)
	return nil
}

type marksCopySource struct {
	students    int
	semesters   int
	coursesSem  int
	total       int
	cur         int
	rng         *rand.Rand
	currentVals [6]any
}

func newMarksCopySource(students, semesters, coursesSem int, seed uint64) *marksCopySource {
	return &marksCopySource{
		students:   students,
		semesters:  semesters,
		coursesSem: coursesSem,
		total:      students * semesters * coursesSem,
		rng:        rand.New(rand.NewPCG(seed+1, seed^0x9e3779b97f4a7c15)), //nolint:gosec // deterministic seed data
	}
}

func (m *marksCopySource) Next() bool {
	if m.cur >= m.total {
		return false
	}
	perStudent := m.semesters * m.coursesSem
	stuIdx := m.cur / perStudent
	rem := m.cur % perStudent
	sem := (rem / m.coursesSem) + 1
	courseID := rem + 1 // courses 1..48 correspond to (sem-1)*6 + (1..6)

	internal := 15 + m.rng.IntN(16) // 15..30
	external := defaultMinMarks - 15 + m.rng.IntN(41)
	if external > 70 {
		external = 70
	}
	totalScore := internal + external
	gp := float64(totalScore) / 10.0
	if gp > 10.0 {
		gp = 10.0
	}

	m.currentVals[0] = stuIdx + 1
	m.currentVals[1] = courseID
	m.currentVals[2] = sem
	m.currentVals[3] = internal
	m.currentVals[4] = external
	m.currentVals[5] = gp
	m.cur++
	return true
}

func (m *marksCopySource) Values() ([]any, error) {
	return m.currentVals[:], nil
}

func (m *marksCopySource) Err() error { return nil }
