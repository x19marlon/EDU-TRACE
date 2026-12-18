-- esquema inicial del core
-- usa IF NOT EXISTS para adoptar las bases creadas antes de las migraciones
-- +goose Up
CREATE TABLE IF NOT EXISTS users (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  email TEXT NOT NULL UNIQUE,
  role TEXT NOT NULL CHECK (role IN ('student', 'teacher', 'monitor')),
  password_hash TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  compiles INTEGER NOT NULL DEFAULT 0,
  feedbacks INTEGER NOT NULL DEFAULT 0,
  last_active_at TIMESTAMPTZ,
  recovery_hash TEXT NOT NULL DEFAULT '',
  consent_at TIMESTAMPTZ,
  consent_version TEXT NOT NULL DEFAULT '',
  email_notifications BOOLEAN NOT NULL DEFAULT TRUE,
  reset_hash TEXT NOT NULL DEFAULT '',
  reset_expires_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS sessions (
  token_hash TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS courses (
  id TEXT PRIMARY KEY,
  teacher_id TEXT NOT NULL REFERENCES users(id),
  name TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  review_minutes_max DOUBLE PRECISION,
  batch_hours_max DOUBLE PRECISION,
  feedback_hours_max DOUBLE PRECISION,
  closed_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS courses_teacher ON courses(teacher_id);


CREATE TABLE IF NOT EXISTS class_groups (
  id TEXT PRIMARY KEY,
  course_id TEXT NOT NULL REFERENCES courses(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  join_code TEXT NOT NULL UNIQUE,
  created_at TIMESTAMPTZ NOT NULL,
  ai_mode TEXT NOT NULL DEFAULT 'supervisada' CHECK (ai_mode IN ('supervisada', 'inmediata'))
);


CREATE TABLE IF NOT EXISTS group_students (
  group_id TEXT NOT NULL REFERENCES class_groups(id) ON DELETE CASCADE,
  student_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  joined_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (group_id, student_id)
);
CREATE INDEX IF NOT EXISTS group_students_student ON group_students(student_id);

CREATE TABLE IF NOT EXISTS assignments (
  id TEXT PRIMARY KEY,
  group_id TEXT NOT NULL REFERENCES class_groups(id) ON DELETE CASCADE,
  title TEXT NOT NULL,
  statement TEXT NOT NULL,
  rubric TEXT NOT NULL DEFAULT '',
  due_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL,
  allow_late BOOLEAN NOT NULL DEFAULT TRUE,
  late_until TIMESTAMPTZ,
  late_penalty DOUBLE PRECISION,
  evaluation BOOLEAN NOT NULL DEFAULT FALSE
);

CREATE TABLE IF NOT EXISTS assignment_files (   
  id TEXT PRIMARY KEY,
  assignment_id TEXT NOT NULL REFERENCES assignments(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  size BIGINT NOT NULL,
  content_type TEXT NOT NULL DEFAULT '',
  position INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS submissions (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('official', 'attempt')),
  group_id  TEXT NOT NULL REFERENCES class_groups(id) ON DELETE CASCADE,
  assignment_id TEXT REFERENCES assignments(id) ON DELETE SET NULL,
  student_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL,
  success BOOLEAN NOT NULL,
  run_error TEXT NOT NULL DEFAULT '',
  exit_code INTEGER NOT NULL,
  lines INTEGER NOT NULL,
  has_ai_feedback BOOLEAN NOT NULL,
  error_summary TEXT NOT NULL DEFAULT '',
  code_hash TEXT NOT NULL DEFAULT '',
  code TEXT NOT NULL,
  stdin TEXT NOT NULL DEFAULT '',
  compiler_output TEXT NOT NULL DEFAULT '',
  program_output TEXT NOT NULL DEFAULT '',
  ai_feedback TEXT NOT NULL DEFAULT '',
  ai_feedback_informal TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS submissions_group ON submissions(group_id, kind, created_at);
CREATE INDEX IF NOT EXISTS submissions_student ON submissions(student_id, group_id, created_at);

CREATE TABLE IF NOT EXISTS reviews (
  submission_id TEXT PRIMARY KEY REFERENCES submissions(id) ON DELETE CASCADE,
  teacher_id TEXT NOT NULL REFERENCES users(id),
  ai_feedback TEXT NOT NULL DEFAULT '',
  ai_grade DOUBLE PRECISION,
  ai_reason TEXT NOT NULL DEFAULT '',
  ai_confidence TEXT NOT NULL DEFAULT '',
  ai_at TIMESTAMPTZ,
  feedback TEXT NOT NULL DEFAULT '',
  grade DOUBLE PRECISION,
  status TEXT NOT NULL CHECK (status IN ('draft', 'returned')),
  returned_at TIMESTAMPTZ,
  updated_at TIMESTAMPTZ NOT NULL,
  ai_discarded_at TIMESTAMPTZ,
  feedback_origin TEXT NOT NULL DEFAULT '',
  review_ms BIGINT NOT NULL DEFAULT 0,
  ai_minutes INTEGER,
  ai_model TEXT NOT NULL DEFAULT '',
  ai_prompt TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS group_monitors (
  group_id TEXT NOT NULL REFERENCES class_groups(id) ON DELETE CASCADE,
  monitor_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  added_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (group_id, monitor_id)
);
CREATE INDEX IF NOT EXISTS group_monitors_monitor ON group_monitors(monitor_id);

CREATE TABLE IF NOT EXISTS monitor_feedback (
  id TEXT PRIMARY KEY,
  submission_id TEXT NOT NULL REFERENCES submissions(id) ON DELETE CASCADE,
  monitor_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  body TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS monitor_feedback_submission ON monitor_feedback(submission_id, created_at);

CREATE TABLE IF NOT EXISTS course_raes (
  id TEXT PRIMARY KEY,
  course_id TEXT NOT NULL REFERENCES courses(id) ON DELETE CASCADE,
  code TEXT NOT NULL,
  description TEXT NOT NULL,
  position INTEGER NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS course_raes_course ON course_raes(course_id, position);

CREATE TABLE IF NOT EXISTS review_raes (
  submission_id TEXT NOT NULL REFERENCES submissions(id) ON DELETE CASCADE,
  rae_id TEXT NOT NULL REFERENCES course_raes(id) ON DELETE CASCADE,
  level TEXT NOT NULL DEFAULT '' CHECK (level IN ('', 'bajo', 'medio', 'alto')),
  ai_level TEXT NOT NULL DEFAULT '' CHECK (ai_level IN ('', 'bajo', 'medio', 'alto')),
  PRIMARY KEY (submission_id, rae_id)
);
CREATE INDEX IF NOT EXISTS review_raes_rae ON review_raes(rae_id);

CREATE TABLE IF NOT EXISTS code_annotations (
  id TEXT PRIMARY KEY,
  submission_id TEXT NOT NULL REFERENCES submissions(id) ON DELETE CASCADE,
  author_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('highlight', 'strike', 'good', 'note', 'drawing')),
  line_start INTEGER,
  line_end INTEGER,
  comment TEXT NOT NULL DEFAULT '',
  data TEXT NOT NULL DEFAULT '',
  sent_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS code_annotations_submission ON code_annotations(submission_id, created_at);

CREATE TABLE IF NOT EXISTS assignment_tests (
  id TEXT PRIMARY KEY,
  assignment_id TEXT NOT NULL REFERENCES assignments(id) ON DELETE CASCADE,
  position INTEGER NOT NULL,
  name TEXT NOT NULL,
  stdin TEXT NOT NULL DEFAULT '',
  expected TEXT NOT NULL,
  match TEXT NOT NULL DEFAULT 'contiene' CHECK (match IN ('contiene', 'exacta')),
  hidden BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX IF NOT EXISTS assignment_tests_assignment ON assignment_tests(assignment_id, position);

CREATE TABLE IF NOT EXISTS submission_tests (
  submission_id TEXT NOT NULL REFERENCES submissions(id) ON DELETE CASCADE,
  test_id TEXT NOT NULL REFERENCES assignment_tests(id) ON DELETE CASCADE,
  passed BOOLEAN NOT NULL,
  output TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (submission_id, test_id)
);
CREATE INDEX IF NOT EXISTS submission_tests_test ON submission_tests(test_id);

CREATE TABLE IF NOT EXISTS ai_jobs (
  submission_id TEXT PRIMARY KEY REFERENCES submissions(id) ON DELETE CASCADE,
  status TEXT NOT NULL CHECK (status IN ('pendiente', 'procesando', 'lista', 'error', 'omitida')),
  attempts INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '',
  enqueued_at TIMESTAMPTZ NOT NULL,
  started_at TIMESTAMPTZ,
  finished_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS ai_jobs_status ON ai_jobs(status, enqueued_at);

CREATE TABLE IF NOT EXISTS audit_log (
  id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
  at TIMESTAMPTZ NOT NULL,
  actor_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  actor_name TEXT NOT NULL,
  actor_role TEXT NOT NULL,
  action TEXT NOT NULL,
  group_id TEXT REFERENCES class_groups(id) ON DELETE CASCADE,
  submission_id TEXT REFERENCES submissions(id) ON DELETE CASCADE,
  detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS audit_log_group ON audit_log(group_id, at);
CREATE INDEX IF NOT EXISTS audit_log_submission ON audit_log(submission_id, at);

CREATE TABLE IF NOT EXISTS ai_requests (
  id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
  at TIMESTAMPTZ NOT NULL,
  kind TEXT NOT NULL,
  group_id TEXT REFERENCES class_groups(id) ON DELETE CASCADE,
  role TEXT NOT NULL,
  first_token_ms BIGINT,
  total_ms BIGINT NOT NULL,
  ok BOOLEAN NOT NULL,
  sections_ok BOOLEAN,
  error TEXT NOT NULL DEFAULT '',
  quality_ok BOOLEAN,
  model TEXT NOT NULL DEFAULT '',
  prompt_version TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS ai_requests_group ON ai_requests(group_id, at);

CREATE TABLE IF NOT EXISTS review_questions (
  id TEXT PRIMARY KEY,
  submission_id TEXT NOT NULL REFERENCES submissions(id) ON DELETE CASCADE,
  body TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  answer TEXT NOT NULL DEFAULT '',
  answered_by TEXT REFERENCES users(id) ON DELETE SET NULL,
  answered_by_name TEXT NOT NULL DEFAULT '',
  answered_role TEXT NOT NULL DEFAULT '',
  answered_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS review_questions_submission ON review_questions(submission_id, created_at);

CREATE TABLE IF NOT EXISTS feedback_ratings (
  id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
  at TIMESTAMPTZ NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('retro_formal', 'retro_informal', 'revision')),
  group_id TEXT REFERENCES class_groups(id) ON DELETE CASCADE,
  submission_id TEXT REFERENCES submissions(id) ON DELETE CASCADE,
  student_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  understood TEXT NOT NULL CHECK (understood IN ('si', 'parcial', 'no')),
  comment TEXT NOT NULL DEFAULT '',
  assignment_id TEXT REFERENCES assignments(id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS feedback_ratings_submission ON feedback_ratings(submission_id, student_id) WHERE submission_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS feedback_ratings_group ON feedback_ratings(group_id);

CREATE TABLE IF NOT EXISTS notifications (
  id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  link TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL,
  read_at TIMESTAMPTZ,
  emailed_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS notifications_user ON notifications(user_id, id);
CREATE INDEX IF NOT EXISTS notifications_pending ON notifications(emailed_at, created_at);

CREATE TABLE IF NOT EXISTS course_teachers (
  course_id TEXT NOT NULL REFERENCES courses(id) ON DELETE CASCADE,
  teacher_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  added_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (course_id, teacher_id)
);
CREATE INDEX IF NOT EXISTS course_teachers_teacher ON course_teachers(teacher_id);
CREATE OR REPLACE VIEW course_staff AS
  SELECT id AS course_id, teacher_id FROM courses
  UNION SELECT course_id, teacher_id FROM course_teachers;

CREATE TABLE IF NOT EXISTS assignment_criteria (
  id TEXT PRIMARY KEY,
  assignment_id TEXT NOT NULL REFERENCES assignments(id) ON DELETE CASCADE,
  position INTEGER NOT NULL,
  name TEXT NOT NULL,
  points DOUBLE PRECISION NOT NULL
);
CREATE INDEX IF NOT EXISTS assignment_criteria_assignment ON assignment_criteria(assignment_id, position);

CREATE TABLE IF NOT EXISTS review_criteria (
  submission_id TEXT NOT NULL REFERENCES submissions(id) ON DELETE CASCADE,
  criterion_id TEXT NOT NULL REFERENCES assignment_criteria(id) ON DELETE CASCADE,
  score DOUBLE PRECISION NOT NULL,
  PRIMARY KEY (submission_id, criterion_id)
);

CREATE TABLE IF NOT EXISTS practice_results (
  student_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  exercise_id TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0,
  best_passed INTEGER NOT NULL DEFAULT 0,
  total INTEGER NOT NULL DEFAULT 0,
  solved_at TIMESTAMPTZ,
  last_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (student_id, exercise_id)
);

CREATE TABLE IF NOT EXISTS group_examples (
  group_id   TEXT NOT NULL REFERENCES class_groups(id) ON DELETE CASCADE,
  example_id TEXT NOT NULL,
  added_at   TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (group_id, example_id)
);

CREATE TABLE IF NOT EXISTS outbox (
  id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
  topic TEXT NOT NULL,
  payload TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  sent_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS outbox_pending ON outbox(sent_at, id);
