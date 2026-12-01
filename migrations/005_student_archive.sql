-- Removing a person who has payments would lose their history, so they are
-- archived instead: hidden from registration, reminders and payment matching,
-- while their payments stay in reports.
ALTER TABLE students ADD COLUMN archived_at DATETIME;
