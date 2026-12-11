CREATE TABLE IF NOT EXISTS students (
    id serial PRIMARY KEY,
    roll_no text UNIQUE NOT NULL,
    name text NOT NULL,
    dob date NOT NULL,
    program text NOT NULL,
    batch int NOT NULL,
    password_hash text NOT NULL
);

CREATE TABLE IF NOT EXISTS courses (
    id serial PRIMARY KEY,
    code text UNIQUE NOT NULL,
    title text NOT NULL,
    credits int NOT NULL
);

CREATE TABLE IF NOT EXISTS marks (
    student_id int NOT NULL REFERENCES students(id),
    course_id int NOT NULL REFERENCES courses(id),
    semester int NOT NULL,
    internal int NOT NULL,
    external int NOT NULL,
    grade_point numeric(3,1) NOT NULL,
    PRIMARY KEY (student_id, semester, course_id)
);

CREATE INDEX IF NOT EXISTS idx_students_cohort ON students(program, batch);
CREATE INDEX IF NOT EXISTS idx_marks_sem_stu ON marks(semester, student_id) INCLUDE (course_id, grade_point);
CREATE INDEX IF NOT EXISTS idx_marks_stu_sem ON marks(student_id, semester) INCLUDE (course_id, grade_point);

CREATE TABLE IF NOT EXISTS sessions (
    id text PRIMARY KEY,
    student_id int NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_seen timestamptz NOT NULL DEFAULT now()
);
-- deliberately: no index on sessions(created_at) and no cleanup job
