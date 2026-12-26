package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestTerminalMenuNavigation(t *testing.T) {
	var output bytes.Buffer
	menu := terminalMenu{
		input:  strings.NewReader("1\n2\n0\n0\n2\n99\njunk\n0\n"),
		output: &output, ansi: true, color: true,
		run: func(context.Context, menuAction) error {
			t.Fatal("navigation should not execute a command")
			return nil
		},
	}
	if err := menu.open(context.Background(), egressGuardMenu()); err != nil {
		t.Fatal(err)
	}
	screens := strings.Split(output.String(), "\x1b[2J\x1b[H")
	expected := []string{"Main menu", "Web dashboard", "Dashboard / Network access", "Web dashboard", "Main menu", "Services", "Main menu", "Main menu"}
	if len(screens) != len(expected)+2 {
		t.Fatalf("got %d screen clears, want %d", len(screens)-1, len(expected)+1)
	}
	for index, title := range expected {
		if !strings.Contains(screens[index+1], title) {
			t.Errorf("screen %d did not contain %q", index+1, title)
		}
	}
	if !strings.Contains(screens[1], "\x1b[1;96m0\x1b[0m  Exit") ||
		!strings.Contains(screens[2], "\x1b[1;96m0\x1b[0m  Back") {
		t.Fatal("zero does not show the expected action for the current level")
	}
	if !strings.Contains(screens[7], "Choose one of the numbers shown.") {
		t.Fatal("invalid option did not show a helpful message")
	}
}

func TestTerminalMenuConfirmationAndActionError(t *testing.T) {
	var output bytes.Buffer
	var commands []string
	menu := terminalMenu{
		input:  strings.NewReader("1\n2\n1\nn\n1\ny\n\n0\n0\n0\n"),
		output: &output,
		run: func(_ context.Context, action menuAction) error {
			if !action.privileged {
				t.Error("enabling HTTP should request root access")
			}
			commands = append(commands, strings.Join(action.args, " "))
			return errors.New("test restart failure")
		},
	}
	if err := menu.open(context.Background(), egressGuardMenu()); err != nil {
		t.Fatal(err)
	}
	if len(commands) != 1 || commands[0] != "enable-http" {
		t.Fatalf("executed commands = %v, want one enable-http", commands)
	}
	if !strings.Contains(output.String(), "test restart failure") || strings.Contains(output.String(), "\x1b") {
		t.Fatal("failed action should report the error without ANSI in plain mode")
	}
}

func TestTerminalMenuUninstallPausesBeforeExit(t *testing.T) {
	var output bytes.Buffer
	menu := terminalMenu{
		input:  strings.NewReader("4\n3\nyes\n\n"),
		output: &output,
		run: func(_ context.Context, action menuAction) error {
			if got := strings.Join(action.args, " "); got != "uninstall --yes" {
				t.Errorf("command = %q, want uninstall --yes after confirmation", got)
			}
			return nil
		},
	}
	if err := menu.open(context.Background(), egressGuardMenu()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Press Enter to exit") {
		t.Fatal("uninstall should leave its result on screen until the user presses Enter")
	}
}
