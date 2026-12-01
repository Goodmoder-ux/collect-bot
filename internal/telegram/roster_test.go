package telegram

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Goodmoder-ux/collect-bot/internal/domain"
	"gopkg.in/telebot.v3"
)

const testAdminID = 42 // fakeContext.Sender

type fakeRoster struct {
	domain.StudentRepository
	roster   []domain.Student
	imported []string
}

func (f *fakeRoster) Search(context.Context, string) ([]domain.Student, error) { return f.roster, nil }

func (f *fakeRoster) ImportNames(_ context.Context, names []string) (int, error) {
	f.imported = append(f.imported, names...)
	return len(names), nil
}

func newTestRoster() (*rosterImport, *fakeRoster) {
	repo := &fakeRoster{roster: []domain.Student{{ID: 1, FullName: "Сокіл"}}}
	return newRosterImport(repo, testAdminID), repo
}

func TestRosterCandidates(t *testing.T) {
	lines := []string{"  Вовк ", "", "сокіл", "Грім", "вовк", strings.Repeat("я", rosterMaxNameLength+1), "Сірий   Лис"}
	added, existing, tooLong := rosterCandidates(lines, []domain.Student{{FullName: "Сокіл"}})
	if want := []string{"Вовк", "Грім", "Сірий Лис"}; !slices.Equal(added, want) {
		t.Fatalf("added = %v, want %v", added, want)
	}
	if !slices.Equal(existing, []string{"сокіл"}) {
		t.Fatalf("existing = %v, want the callsign already on the roster, whatever its case", existing)
	}
	if len(tooLong) != 1 {
		t.Fatalf("tooLong = %v, want the overlong line", tooLong)
	}
}

func TestRosterImportByTextNeedsConfirmation(t *testing.T) {
	r, repo := newTestRoster()
	if handled, _ := r.text(&fakeContext{text: "Вовк"}); handled {
		t.Fatal("text must be left to other handlers until the admin starts adding people")
	}
	if err := r.start(&fakeContext{}); err != nil {
		t.Fatal(err)
	}
	if handled, _ := r.text(&fakeContext{text: "/foo"}); handled {
		t.Fatal("an unknown command must not become a callsign")
	}
	c := &fakeContext{text: "Вовк\nСокіл\nГрім"}
	handled, err := r.text(c)
	if err != nil || !handled {
		t.Fatalf("handled = %v, err = %v", handled, err)
	}
	if len(repo.imported) != 0 {
		t.Fatalf("imported %v before confirmation", repo.imported)
	}
	if !strings.Contains(c.sent[0], "Буде додано до списку (2)") || !strings.Contains(c.sent[0], "Уже є у списку, пропущено (1)") {
		t.Fatalf("preview = %q", c.sent[0])
	}
	if got := c.buttons(); !slices.Equal(got, []string{"roster_add_confirm|", "roster_add_cancel|"}) {
		t.Fatalf("buttons = %v", got)
	}

	c = &fakeContext{}
	if err := r.confirm(c); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(repo.imported, []string{"Вовк", "Грім"}) {
		t.Fatalf("imported = %v, want only the new callsigns", repo.imported)
	}
	if !strings.Contains(c.edited[0], "Додано до списку: 2") {
		t.Fatalf("result = %q", c.edited[0])
	}
	var ue *userError
	if err := r.confirm(&fakeContext{}); !errors.As(err, &ue) {
		t.Fatalf("a second confirmation: err = %v, want a user-facing error", err)
	}
	if handled, _ := r.text(&fakeContext{text: "Ще один"}); handled {
		t.Fatal("after saving, text must go back to other handlers")
	}
}

func TestRosterImportWithNothingNewKeepsWaiting(t *testing.T) {
	r, _ := newTestRoster()
	_ = r.start(&fakeContext{})
	c := &fakeContext{text: "Сокіл"}
	if _, err := r.text(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.sent[0], "Нових позивних немає") || len(c.buttons()) != 0 {
		t.Fatalf("preview = %q, buttons = %v", c.sent[0], c.buttons())
	}
	if !r.waiting(testAdminID) {
		t.Fatal("the admin should be able to send a corrected list")
	}
}

func TestRosterImportCancel(t *testing.T) {
	r, repo := newTestRoster()
	_ = r.start(&fakeContext{})
	_, _ = r.text(&fakeContext{text: "Вовк"})
	if err := r.cancel(&fakeContext{}); err != nil {
		t.Fatal(err)
	}
	var ue *userError
	if err := r.confirm(&fakeContext{}); !errors.As(err, &ue) || len(repo.imported) != 0 {
		t.Fatalf("confirm after cancel: err = %v, imported = %v", err, repo.imported)
	}
}

func documentContext(content string, size int64) *fakeContext {
	return &fakeContext{message: &telebot.Message{Document: &telebot.Document{
		File: telebot.File{FileID: "f", FileSize: size}, FileName: "list.txt",
	}}, text: content}
}

func TestRosterImportFromFile(t *testing.T) {
	r, repo := newTestRoster()
	r.download = func(c telebot.Context, _ *telebot.File) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(c.Text())), nil
	}

	c := documentContext("Вовк", 10)
	if err := r.document(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.sent[0], "/students") {
		t.Fatalf("a file sent without starting an import should get a hint, got %q", c.sent)
	}

	_ = r.start(&fakeContext{})
	c = documentContext("\xef\xbb\xbfВовк\r\nГрім\r\n\r\n", 20)
	if err := r.document(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.sent[0], "• Вовк\n• Грім\n") {
		t.Fatalf("preview = %q", c.sent[0])
	}
	if err := r.confirm(&fakeContext{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(repo.imported, []string{"Вовк", "Грім"}) {
		t.Fatalf("imported = %v", repo.imported)
	}
}

func TestRosterImportRejectsBadFiles(t *testing.T) {
	r, _ := newTestRoster()
	r.download = func(c telebot.Context, _ *telebot.File) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(c.Text())), nil
	}
	_ = r.start(&fakeContext{})
	if err := r.document(documentContext("x", rosterMaxFileSize+1)); !errors.Is(err, errRosterFileTooBig) {
		t.Fatalf("big file: err = %v", err)
	}
	if err := r.document(documentContext("\x89PNG\x00\x01", 6)); !errors.Is(err, errRosterFileNotText) {
		t.Fatalf("binary file: err = %v", err)
	}
	if !r.waiting(testAdminID) {
		t.Fatal("after a bad file the admin should be able to send another one")
	}
}

func TestRosterIgnoresOtherPeople(t *testing.T) {
	r := newRosterImport(&fakeRoster{}, testAdminID+1)
	r.state[testAdminID] = nil // even if the state were somehow there
	if handled, _ := r.text(&fakeContext{text: "Вовк"}); handled {
		t.Fatal("text from someone who is not the admin must not be handled")
	}
	c := documentContext("Вовк", 4)
	if err := r.document(c); err != nil || len(c.sent) != 0 {
		t.Fatalf("a file from someone who is not the admin: err = %v, sent = %v", err, c.sent)
	}
}

func TestStudentListOffersAdding(t *testing.T) {
	b := &Bot{students: &fakeRoster{}}
	c := &fakeContext{}
	if err := b.renderStudentList(c, "", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.sent[0], "Список учасників порожній") || !slices.Equal(c.buttons(), []string{"roster_add|"}) {
		t.Fatalf("empty roster: text = %q, buttons = %v", c.sent[0], c.buttons())
	}

	b = &Bot{students: &fakeRoster{roster: []domain.Student{{ID: 1, FullName: "Сокіл"}}}}
	c = &fakeContext{}
	if err := b.renderStudentList(c, "", false); err != nil {
		t.Fatal(err)
	}
	want := []string{"admin_student|1", "roster_add|", "admin_students_help|"}
	if got := c.buttons(); !slices.Equal(got, want) {
		t.Fatalf("buttons = %v, want %v", got, want)
	}
}
