package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Goodmoder-ux/collect-bot/internal/domain"
	"gopkg.in/telebot.v3"
)

// profileButton returns to a person's profile.
func profileButton(text string, studentID int64) telebot.Btn {
	return telebot.Btn{Unique: "admin_student_back", Text: text, Data: strconv.FormatInt(studentID, 10)}
}

func studentListButton() telebot.Btn {
	return telebot.Btn{Unique: "admin_students_back", Text: "👥 До списку", Data: ""}
}

// confirmStudentRemove explains what removing a person does before it happens:
// someone with payments is archived so their history stays.
func (b *Bot) confirmStudentRemove(c telebot.Context, payments domain.PaymentRepository) error {
	studentID, err := parseCallbackID(c.Data(), "student")
	if err != nil {
		return err
	}
	student, err := b.students.GetByID(context.Background(), studentID)
	if err != nil {
		return fmt.Errorf("students: get for removal: %w", err)
	}
	history, err := payments.ListForStudent(context.Background(), studentID)
	if err != nil {
		return fmt.Errorf("students: list payments for removal: %w", err)
	}
	text := fmt.Sprintf("Видалити «%s» зі списку?\nЦю дію не можна скасувати.", student.FullName)
	if len(history) > 0 {
		text = fmt.Sprintf("Прибрати «%s» зі списку?\n\n"+
			"У цього запису є платежі (%d), тому він не видаляється, а переходить в архів: "+
			"історія платежів збережеться, а нагадування й автоматичне зарахування припиняться.\n"+
			"Запис можна буде знайти через /students і відновити.", student.FullName, len(history))
	}
	if student.TelegramID != nil {
		text += "\n\nTelegram-акаунт буде відв'язано, і людина втратить доступ до бота."
	}
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(
		telebot.Btn{Unique: "admin_student_remove_confirm", Text: "✅ Так, видалити", Data: strconv.FormatInt(studentID, 10)},
		profileButton("↩️ Назад", studentID),
	))
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit(text, markup)
}

func (b *Bot) removeStudent(c telebot.Context) error {
	studentID, err := parseCallbackID(c.Data(), "student")
	if err != nil {
		return err
	}
	student, err := b.students.GetByID(context.Background(), studentID)
	if err != nil {
		return fmt.Errorf("students: get for removal: %w", err)
	}
	archived, err := b.students.Remove(context.Background(), studentID)
	if err != nil {
		return fmt.Errorf("students: remove: %w", err)
	}
	markup := &telebot.ReplyMarkup{}
	text := fmt.Sprintf("🗑 «%s» видалено зі списку.", student.FullName)
	if archived {
		text = fmt.Sprintf("🗄 «%s» прибрано зі списку й перенесено в архів. Історію платежів збережено.", student.FullName)
		markup.Inline(markup.Row(profileButton("👤 Відкрити запис", studentID), studentListButton()))
	} else {
		markup.Inline(markup.Row(studentListButton()))
	}
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit(text, markup)
}

func (b *Bot) restoreStudent(c telebot.Context) error {
	studentID, err := parseCallbackID(c.Data(), "student")
	if err != nil {
		return err
	}
	if err := b.students.Restore(context.Background(), studentID); err != nil {
		return fmt.Errorf("students: restore: %w", err)
	}
	student, err := b.students.GetByID(context.Background(), studentID)
	if err != nil {
		return fmt.Errorf("students: get restored: %w", err)
	}
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(profileButton("👤 До профілю", studentID), studentListButton()))
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit(fmt.Sprintf("♻️ «%s» повернуто до списку.\n"+
		"Щоб знову користуватися ботом, людина має надіслати /start і обрати свій позивний.", student.FullName), markup)
}

type renameState struct {
	studentID int64
	name      string // empty while waiting for the new name
}

// rosterRename changes a person's callsign: the admin types the new one and
// confirms it. Payments are matched by the callsign, so the person is told.
type rosterRename struct {
	mu       sync.Mutex
	state    map[int64]renameState
	students domain.StudentRepository
	admin    int64
	notify   func(telegramID int64, text string) bool
}

func newRosterRename(students domain.StudentRepository, adminID int64, notify func(int64, string) bool) *rosterRename {
	return &rosterRename{state: make(map[int64]renameState), students: students, admin: adminID, notify: notify}
}

func (r *rosterRename) reset(userID int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.state[userID]
	delete(r.state, userID)
	return ok
}

func (r *rosterRename) start(c telebot.Context) error {
	studentID, err := parseCallbackID(c.Data(), "student")
	if err != nil {
		return err
	}
	student, err := r.students.GetByID(context.Background(), studentID)
	if err != nil {
		return fmt.Errorf("rename: get person: %w", err)
	}
	r.mu.Lock()
	r.state[c.Sender().ID] = renameState{studentID: studentID}
	r.mu.Unlock()
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(telebot.Btn{Unique: "rename_cancel", Text: "↩️ Назад", Data: strconv.FormatInt(studentID, 10)}))
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit(fmt.Sprintf("✏️ Перейменування «%s»\n\nНадішліть новий позивний. Скасувати: /cancel", student.FullName), markup)
}

// text takes the new name. handled is false when no rename is waiting for it.
func (r *rosterRename) text(c telebot.Context) (handled bool, err error) {
	if c.Sender() == nil || c.Sender().ID != r.admin || strings.HasPrefix(c.Text(), "/") {
		return false, nil
	}
	r.mu.Lock()
	state, ok := r.state[c.Sender().ID]
	r.mu.Unlock()
	if !ok || state.name != "" {
		return false, nil
	}
	name := normalizeRosterName(c.Text())
	switch {
	case name == "":
		return true, c.Send("Позивний не може бути порожнім. Надішліть інший або скасуйте: /cancel")
	case strings.Contains(c.Text(), "\n"):
		return true, c.Send("Надішліть один позивний в одному рядку. Скасувати: /cancel")
	case utf8.RuneCountInString(name) > rosterMaxNameLength:
		return true, c.Send(fmt.Sprintf("Позивний задовгий (понад %d символи). Надішліть коротший або скасуйте: /cancel", rosterMaxNameLength))
	}
	roster, err := r.students.Search(context.Background(), "")
	if err != nil {
		return true, fmt.Errorf("rename: list roster: %w", err)
	}
	var current string
	for _, student := range roster {
		if student.ID == state.studentID {
			current = student.FullName
			continue
		}
		// Case is ignored, as in payment matching.
		if strings.EqualFold(normalizeRosterName(student.FullName), name) {
			return true, c.Send(fmt.Sprintf("Позивний «%s» уже є у списку. Надішліть інший або скасуйте: /cancel", student.FullName))
		}
	}
	if current == "" {
		r.reset(c.Sender().ID)
		return true, newUserError("Цього запису вже немає у списку.")
	}
	if current == name {
		return true, c.Send("Це вже поточний позивний. Надішліть інший або скасуйте: /cancel")
	}
	state.name = name
	r.mu.Lock()
	r.state[c.Sender().ID] = state
	r.mu.Unlock()
	data := strconv.FormatInt(state.studentID, 10)
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(
		telebot.Btn{Unique: "rename_confirm", Text: "✅ Перейменувати", Data: data},
		telebot.Btn{Unique: "rename_cancel", Text: "❌ Скасувати", Data: data},
	))
	return true, c.Send(fmt.Sprintf("Перейменувати «%s» на «%s»?\n\n"+
		"Після цього платежі розпізнаватимуться за новим позивним.", current, name), markup)
}

func (r *rosterRename) confirm(c telebot.Context) error {
	studentID, err := parseCallbackID(c.Data(), "student")
	if err != nil {
		return err
	}
	r.mu.Lock()
	state, ok := r.state[c.Sender().ID]
	if ok && state.studentID == studentID && state.name != "" {
		delete(r.state, c.Sender().ID)
	}
	r.mu.Unlock()
	if !ok || state.studentID != studentID || state.name == "" {
		return newUserError("Ця дія вже неактуальна. Щоб перейменувати, відкрийте профіль через /students.")
	}
	before, err := r.students.GetByID(context.Background(), studentID)
	if err != nil {
		return fmt.Errorf("rename: get person: %w", err)
	}
	if err := r.students.Rename(context.Background(), studentID, state.name); err != nil {
		return fmt.Errorf("rename: save: %w", err)
	}
	text := fmt.Sprintf("✅ Позивний змінено: «%s» → «%s».", before.FullName, state.name)
	if before.TelegramID != nil && before.ArchivedAt == nil {
		if r.notify(*before.TelegramID, fmt.Sprintf("✏️ Ваш позивний у боті змінено на «%s».\n"+
			"Вказуйте його в коментарі до платежу.", state.name)) {
			text += "\nЛюдині надіслано повідомлення про новий позивний."
		} else {
			text += "\nПовідомити людину не вдалося (можливо, вона заблокувала бота)."
		}
	}
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(profileButton("👤 До профілю", studentID), studentListButton()))
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit(text, markup)
}
