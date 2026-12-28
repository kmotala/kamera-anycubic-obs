package main

import (
	"errors"
	"fmt"
)

// message is an error in both languages of the panel. The page picks one, so
// the same stored error can be shown in either.
type message struct {
	pl, en string
	cause  error
}

func say(pl, en string) error { return &message{pl: pl, en: en} }

func because(cause error, pl, en string) error { return &message{pl, en, cause} }

func (m *message) Error() string { return translate(m, "pl") }
func (m *message) Unwrap() error { return m.cause }

func translate(err error, lang string) string {
	var m *message
	if !errors.As(err, &m) {
		return err.Error() // from the system or the network library
	}
	s := m.pl
	if lang == "en" {
		s = m.en
	}
	if m.cause != nil {
		s = fmt.Sprintf("%s: %s", s, translate(m.cause, lang))
	}
	return s
}
