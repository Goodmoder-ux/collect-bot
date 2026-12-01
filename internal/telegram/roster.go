package telegram

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Goodmoder-ux/collect-bot/internal/domain"
	"gopkg.in/telebot.v3"
)

const (
	// rosterMaxFileSize keeps an accidental upload of a big file from being read;
	// thousands of callsigns fit in it.
	rosterMaxFileSize = 64 << 10
	// rosterMaxNameLength is generous for a callsign; a longer line is most
	// likely a pasted paragraph rather than a person.
	rosterMaxNameLength = 64
	// rosterPreviewLimit keeps the preview within one Telegram message.
	rosterPreviewLimit = 30
)

// rosterImport lets the admin add people to the roster from the bot, by typing
// callsigns or by sending a text file. Nothing is saved before the admin
// confirms a preview of what will be added.
type rosterImport struct {
	mu       sync.Mutex
	state    map[int64][]string // nil value: waiting for input; otherwise names to add
	students domain.StudentRepository
	admin    int64
	// download fetches a file the admin sent; nil means the bot's own client.
	download func(c telebot.Context, file *telebot.File) (io.ReadCloser, error)
}

func newRosterImport(students domain.StudentRepository, adminID int64) *rosterImport {
	return &rosterImport{state: make(map[int64][]string), students: students, admin: adminID}
}

// start is the "Додати учасників" button: it waits for callsigns or a file.
func (r *rosterImport) start(c telebot.Context) error {
	r.mu.Lock()
	r.state[c.Sender().ID] = nil
	r.mu.Unlock()
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(telebot.Btn{Unique: "roster_add_back", Text: "↩️ Назад", Data: ""}))
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit("➕ Додавання учасників\n\n"+
		"Надішліть позивний одним повідомленням. Щоб додати кількох, пишіть кожен позивний з нового рядка.\n\n"+
		"Або надішліть текстовий файл (.txt), де кожен рядок — один позивний.\n\n"+
		"Перед збереженням я покажу, кого буде додано. Скасувати: /cancel", markup)
}

// reset forgets an unfinished import and reports whether there was one.
func (r *rosterImport) reset(userID int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.state[userID]
	delete(r.state, userID)
	return ok
}

func (r *rosterImport) waiting(userID int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	names, ok := r.state[userID]
	return ok && names == nil
}

// text handles callsigns typed by the admin. handled is false when no import
// is waiting for input, so the text belongs to someone else.
func (r *rosterImport) text(c telebot.Context) (handled bool, err error) {
	// An unknown command is not a callsign.
	if c.Sender() == nil || c.Sender().ID != r.admin || !r.waiting(c.Sender().ID) || strings.HasPrefix(c.Text(), "/") {
		return false, nil
	}
	return true, r.preview(c, strings.Split(c.Text(), "\n"))
}

// document handles a roster file. Files from other people are ignored.
func (r *rosterImport) document(c telebot.Context) error {
	if c.Sender() == nil || c.Sender().ID != r.admin || c.Message() == nil || c.Message().Document == nil {
		return nil
	}
	if !r.waiting(c.Sender().ID) {
		return c.Send("Щоб додати учасників із файлу, відкрийте /students → «➕ Додати учасників» і надішліть файл ще раз.")
	}
	document := c.Message().Document
	if document.FileSize > rosterMaxFileSize {
		return errRosterFileTooBig
	}
	download := r.download
	if download == nil {
		download = func(c telebot.Context, file *telebot.File) (io.ReadCloser, error) { return c.Bot().File(file) }
	}
	reader, err := download(c, &document.File)
	if err != nil {
		return fmt.Errorf("roster import: download file: %w", err)
	}
	defer reader.Close()
	content, err := io.ReadAll(io.LimitReader(reader, rosterMaxFileSize+1))
	if err != nil {
		return fmt.Errorf("roster import: read file: %w", err)
	}
	lines, err := rosterFileLines(content)
	if err != nil {
		return err
	}
	return r.preview(c, lines)
}

var (
	errRosterFileTooBig = newUserError("Файл завеликий (понад %d КБ). Надішліть текстовий файл, де кожен рядок — один позивний.",
		rosterMaxFileSize>>10)
	errRosterFileNotText = newUserError("Це не схоже на текстовий файл. " +
		"Збережіть список як .txt у кодуванні UTF-8, по одному позивному в рядку.")
)

// rosterFileLines turns a text file into lines. Its errors are meant for the admin.
func rosterFileLines(content []byte) ([]string, error) {
	if len(content) > rosterMaxFileSize {
		return nil, errRosterFileTooBig
	}
	content = bytes.TrimPrefix(content, []byte("\xef\xbb\xbf")) // UTF-8 BOM that Windows editors add
	if !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return nil, errRosterFileNotText
	}
	return strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n"), nil
}

// rosterCandidates sorts input lines into new names, names already on the
// roster, names in the archive and lines too long to be a callsign. Blank lines and repeats within
// the input are dropped. Comparison ignores case, because payment matching
// does too: "Сокіл" and "сокіл" would make every payment ambiguous.
func rosterCandidates(lines []string, roster []domain.Student) (added, existing, archived, tooLong []string) {
	seen := make(map[string]bool, len(roster)+len(lines))
	inArchive := make(map[string]bool)
	for _, student := range roster {
		key := strings.ToLower(normalizeRosterName(student.FullName))
		seen[key] = true
		inArchive[key] = student.ArchivedAt != nil
	}
	inInput := make(map[string]bool, len(lines))
	for _, line := range lines {
		name := normalizeRosterName(line)
		key := strings.ToLower(name)
		switch {
		case name == "" || inInput[key]:
			continue
		case utf8.RuneCountInString(name) > rosterMaxNameLength:
			tooLong = append(tooLong, name)
		case inArchive[key]:
			archived = append(archived, name)
		case seen[key]:
			existing = append(existing, name)
		default:
			added = append(added, name)
		}
		inInput[key] = true
	}
	return added, existing, archived, tooLong
}

// normalizeRosterName collapses the whitespace in a name the admin typed.
func normalizeRosterName(line string) string {
	return strings.Join(strings.Fields(line), " ")
}

func (r *rosterImport) preview(c telebot.Context, lines []string) error {
	roster, err := r.students.Search(context.Background(), "")
	if err != nil {
		return fmt.Errorf("roster import: list roster: %w", err)
	}
	added, existing, archived, tooLong := rosterCandidates(lines, roster)
	var body strings.Builder
	if len(added) == 0 {
		body.WriteString("Нових позивних немає.\n")
	} else {
		fmt.Fprintf(&body, "Буде додано до списку (%d):\n", len(added))
		writeNameList(&body, added)
	}
	if len(existing) > 0 {
		fmt.Fprintf(&body, "\nУже є у списку, пропущено (%d):\n", len(existing))
		writeNameList(&body, existing)
	}
	if len(archived) > 0 {
		fmt.Fprintf(&body, "\nВ архіві, пропущено (%d) — відновіть їх у профілі через /students:\n", len(archived))
		writeNameList(&body, archived)
	}
	if len(tooLong) > 0 {
		fmt.Fprintf(&body, "\nЗадовгі (понад %d символи), пропущено (%d):\n", rosterMaxNameLength, len(tooLong))
		writeNameList(&body, tooLong)
	}
	if len(added) == 0 {
		// Still waiting, so the admin can simply send a corrected list.
		body.WriteString("\nНадішліть інші позивні або скасуйте: /cancel")
		return c.Send(body.String())
	}
	r.mu.Lock()
	r.state[c.Sender().ID] = added
	r.mu.Unlock()
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(
		telebot.Btn{Unique: "roster_add_confirm", Text: "✅ Додати", Data: ""},
		telebot.Btn{Unique: "roster_add_cancel", Text: "❌ Скасувати", Data: ""},
	))
	return c.Send(body.String(), markup)
}

func writeNameList(body *strings.Builder, names []string) {
	for i, name := range names {
		if i == rosterPreviewLimit {
			fmt.Fprintf(body, "…і ще %d\n", len(names)-rosterPreviewLimit)
			return
		}
		fmt.Fprintf(body, "• %s\n", name)
	}
}

func (r *rosterImport) confirm(c telebot.Context) error {
	r.mu.Lock()
	names := r.state[c.Sender().ID]
	if names != nil {
		delete(r.state, c.Sender().ID)
	}
	r.mu.Unlock()
	if names == nil {
		return newUserError("Ця дія вже неактуальна. Щоб додати учасників, почніть заново: /students → «➕ Додати учасників».")
	}
	added, err := r.students.ImportNames(context.Background(), names)
	if err != nil {
		return fmt.Errorf("roster import: save: %w", err)
	}
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(
		telebot.Btn{Unique: "roster_add", Text: "➕ Додати ще", Data: ""},
		telebot.Btn{Unique: "admin_students_back", Text: "👥 До списку", Data: ""},
	))
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit(fmt.Sprintf("✅ Додано до списку: %d.\n"+
		"Тепер ці люди можуть надіслати боту /start і обрати свій позивний.", added), markup)
}

func (r *rosterImport) cancel(c telebot.Context) error {
	r.reset(c.Sender().ID)
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit("Додавання учасників скасовано.")
}
