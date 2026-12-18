package auth

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"github.com/marlon/edu-trace/internal/pgdb/pgtest"
)

// dos stores sobre la misma base hacen de dos replicas del servidor
func twoReplicas(t *testing.T) (*Store, *Store) {
	t.Helper()
	url := pgtest.NewDB(t)
	a, err := OpenStore(url, t.TempDir(), time.Hour)
	mustNoErr(t, err)
	t.Cleanup(func() { a.Close() })
	b, err := OpenStore(url, t.TempDir(), time.Hour)
	mustNoErr(t, err)
	t.Cleanup(func() { b.Close() })
	return a, b
}

// los intentos fallidos en una replica cuentan en la otra
func TestLimiterSharedAcrossReplicas(t *testing.T) {
	a, b := twoReplicas(t)
	la, lb := a.NewLimiter("login", 3, time.Hour), b.NewLimiter("login", 3, time.Hour)
	la.Fail("1.2.3.4")
	lb.Fail("1.2.3.4")
	if la.Blocked("1.2.3.4") {
		t.Fatal("con 2 de 3 intentos aun no debe bloquear")
	}
	la.Fail("1.2.3.4")
	if !lb.Blocked("1.2.3.4") {
		t.Fatal("la otra replica debe ver los 3 intentos")
	}
	if lb.Blocked("5.6.7.8") || a.NewLimiter("unirse", 3, time.Hour).Blocked("1.2.3.4") {
		t.Fatal("el limite es por clave y por nombre")
	}
}

// 20 pedidos en paralelo repartidos en dos replicas: solo pasan los del maximo
func TestLimiterTakeConcurrent(t *testing.T) {
	a, b := twoReplicas(t)
	la, lb := a.NewLimiter("ia_hora", 5, time.Hour), b.NewLimiter("ia_hora", 5, time.Hour)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(l *LoginLimiter) {
			defer wg.Done()
			if _, pass := l.Take("ana"); pass {
				ok.Add(1)
			}
		}(map[bool]*LoginLimiter{true: la, false: lb}[i%2 == 0])
	}
	wg.Wait()
	if ok.Load() != 5 {
		t.Fatalf("pasaron %d pedidos, el maximo es 5", ok.Load())
	}
}

// una compilacion en curso en una replica bloquea la del mismo usuario en la otra
func TestSingleFlightAcrossReplicas(t *testing.T) {
	a, b := twoReplicas(t)
	u := &User{ID: "ana"}
	started, release := make(chan struct{}), make(chan struct{})
	slow := a.NewSingleFlight("compilar").Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
	}))
	fast := b.NewSingleFlight("compilar").Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := func() *http.Request { return httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(t.Context(), ctxKey{}, u)) }
	done := make(chan struct{})
	go func() { slow.ServeHTTP(httptest.NewRecorder(), req()); close(done) }()
	<-started
	rec := httptest.NewRecorder()
	fast.ServeHTTP(rec, req())
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("con una compilacion en curso debia dar 429, dio %d", rec.Code)
	}
	close(release)
	<-done
	rec = httptest.NewRecorder()
	fast.ServeHTTP(rec, req())
	if rec.Code != http.StatusOK {
		t.Fatalf("al terminar la primera debia dejar pasar, dio %d", rec.Code)
	}
}

// una marca que quedo de un proceso caido se libera al vencer
func TestSingleFlightStaleMark(t *testing.T) {
	s := newTestStore(t)
	_, err := s.db.Exec(`INSERT INTO inflight (key, token, until) VALUES ('compilar:ana', 'x', ?)`, fmtTime(time.Now().Add(-time.Second)))
	mustNoErr(t, err)
	if ok, err := s.NewSingleFlight("compilar").acquire("compilar:ana", "y"); err != nil || !ok {
		t.Fatalf("la marca vencida debia poder tomarse: %v %v", ok, err)
	}
}

// un trabajo que quedo procesando en una replica caida se retoma al vencer su plazo
func TestClaimJobLease(t *testing.T) {
	f := newClass(t)
	s := f.s
	f.submit(t, f.ana, KindOfficial, nil) // entrega que entra a la cola
	_, err := s.db.Exec(`UPDATE ai_jobs SET status = 'procesando', started_at = ?`, fmtTime(time.Now().Add(-10*time.Minute)))
	mustNoErr(t, err)
	if job, _ := s.ClaimJob(time.Minute, time.Hour); job != nil {
		t.Fatal("dentro del plazo el trabajo sigue siendo de la otra replica")
	}
	if job, _ := s.ClaimJob(time.Minute, 5*time.Minute); job == nil {
		t.Fatal("vencido el plazo el trabajo debe retomarse")
	}
}

// los adjuntos que estaban en disco antes de la fase 3 pasan a la base al abrir el store
func TestImportAttachmentFiles(t *testing.T) {
	url := pgtest.NewDB(t)
	dir := t.TempDir()
	s, err := OpenStore(url, dir, time.Hour)
	mustNoErr(t, err)
	prof, err := s.CreateUser("Elena", "elena@u.edu", "password123", RoleTeacher)
	mustNoErr(t, err)
	c, err := s.CreateCourse(prof.ID, "Programación I")
	mustNoErr(t, err)
	g, err := s.CreateGroup(prof.ID, c.ID, "Grupo 1")
	mustNoErr(t, err)
	a, err := s.CreateAssignment(prof.ID, g.ID, "Taller", "S", "", nil, AssignmentPolicy{AllowLate: true}, []FileUpload{{Name: "a.txt", Body: strings.NewReader("viejo")}})
	mustNoErr(t, err)
	_, err = s.db.Exec(`UPDATE assignment_files SET data = NULL`) // como una base de la fase 2
	mustNoErr(t, err)
	mustNoErr(t, os.MkdirAll(s.assignmentDir(a.ID), 0o700))
	mustNoErr(t, os.WriteFile(filepath.Join(s.assignmentDir(a.ID), a.Files[0].ID), []byte("en disco"), 0o600))
	s.Close()
	s, err = OpenStore(url, dir, time.Hour) // al reabrir importa
	mustNoErr(t, err)
	defer s.Close()
	_, body, err := s.AssignmentFileData(prof, a.ID, a.Files[0].ID)
	if err != nil || string(body) != "en disco" {
		t.Fatalf("el adjunto debia pasar a la base: %q %v", body, err)
	}
}
