package gradebook

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

type fakeStore struct {
	mu       sync.Mutex
	sessions map[string]Session
	students map[string]Student
}

func newFakeStore() *fakeStore {
	hash, _ := bcrypt.GenerateFromPassword([]byte("pass-NIT2024-00001"), bcrypt.MinCost)
	return &fakeStore{
		sessions: make(map[string]Session),
		students: map[string]Student{
			"NIT2024-00001": {
				ID:           1,
				RollNo:       "NIT2024-00001",
				Name:         "Aarav Sharma",
				Program:      "CSE",
				Batch:        2024,
				PasswordHash: string(hash),
			},
		},
	}
}

func (f *fakeStore) CreateSession(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[id] = Session{ID: id}
	return nil
}

func (f *fakeStore) GetSession(_ context.Context, id string) (Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return Session{}, ErrNotFound
	}
	return s, nil
}

func (f *fakeStore) UpdateSessionStudent(_ context.Context, id string, studentID int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[id] = Session{ID: id, StudentID: &studentID}
	return nil
}

func (f *fakeStore) DeleteSession(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, id)
	return nil
}

func (f *fakeStore) GetStudentByRoll(_ context.Context, rollNo string) (Student, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.students[rollNo]
	if !ok {
		return Student{}, ErrNotFound
	}
	return st, nil
}

func (f *fakeStore) GetSemesterResult(_ context.Context, _ int, semester int, _ bool) (SemesterResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.students["NIT2024-00001"]
	return SemesterResult{
		Student:   st,
		Semester:  semester,
		SGPA:      9.1,
		CGPA:      8.9,
		Rank:      3,
		BatchSize: 2500,
		Marks: []MarkRow{
			{CourseCode: "NIT801", Title: "Core Subject", Credits: 4, Semester: semester, Internal: 28, External: 62, GradePoint: 9.0},
		},
	}, nil
}

func (f *fakeStore) GetMarksheet(ctx context.Context, studentID int, liveRank bool) ([]SemesterResult, error) {
	res, err := f.GetSemesterResult(ctx, studentID, 8, liveRank)
	if err != nil {
		return nil, err
	}
	return []SemesterResult{res}, nil
}

func (f *fakeStore) ResetSessions(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.sessions)
	return nil
}

func (f *fakeStore) PoolStats() PoolStats { return PoolStats{} }

func TestGradebookFlowAndChaos(t *testing.T) {
	fs := newFakeStore()
	srv, err := NewServer(Config{
		Workers:       10,
		NaiveSessions: true,
		LiveRank:      true,
		AdminToken:    "secret",
	}, fs)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	adm := httptest.NewServer(srv.AdminHandler())
	defer adm.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	// GET / creates a naive session cookie.
	resp, err := client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d", resp.StatusCode)
	}
	if len(fs.sessions) != 1 {
		t.Fatalf("expected 1 naive session, got %d", len(fs.sessions))
	}

	// POST /login -> redirects to /results?sem=8.
	form := url.Values{"roll_no": {"NIT2024-00001"}, "password": {"pass-NIT2024-00001"}}
	resp, err = client.PostForm(ts.URL+"/login", form)
	if err != nil {
		t.Fatalf("POST /login: %v", err)
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(buf.String(), `data-page="results"`) {
		t.Fatalf("expected results page marker, got %s", buf.String())
	}

	// GET /results/marksheet.
	resp, err = client.Get(ts.URL + "/results/marksheet")
	if err != nil {
		t.Fatalf("GET /results/marksheet: %v", err)
	}
	buf.Reset()
	_, _ = buf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(buf.String(), `data-page="marksheet"`) {
		t.Fatalf("expected marksheet marker")
	}

	// Chaos auth + cpu_multiplier rounding.
	req, _ := http.NewRequest(http.MethodPost, adm.URL+"/admin/chaos", strings.NewReader(`{"cpu_multiplier":2.6}`))
	resp, _ = http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodPost, adm.URL+"/admin/chaos", strings.NewReader(`{"cpu_multiplier":2.6}`))
	req.Header.Set("Authorization", "Bearer secret")
	resp, _ = http.DefaultClient.Do(req)
	var cs ChaosState
	_ = json.NewDecoder(resp.Body).Decode(&cs)
	_ = resp.Body.Close()
	if cs.CPURepeat() != 3 {
		t.Fatalf("CPURepeat() = %d, want 3", cs.CPURepeat())
	}
}
