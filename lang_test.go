package main

import (
	"errors"
	"io"
	"testing"
)

func TestMessagesInBothLanguages(t *testing.T) {
	err := because(because(io.EOF, "b", "B"), "a", "A")
	if translate(err, "pl") != "a: b: EOF" || translate(err, "en") != "A: B: EOF" || !errors.Is(err, io.EOF) {
		t.Fatal(translate(err, "pl"), translate(err, "en"))
	}
	if translate(errCloud, "en") == translate(errCloud, "pl") || translate(io.EOF, "en") != "EOF" {
		t.Fatal("wrong translation")
	}
}
