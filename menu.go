package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/mattn/go-isatty"
)

type menuPage struct {
	title       string
	description string
	entries     []menuEntry
}

type menuEntry struct {
	title       string
	description string
	page        *menuPage
	action      menuAction
}

type menuAction struct {
	program    string
	args       []string
	privileged bool
	details    string
	confirm    string
	exitOnDone bool
}

type terminalMenu struct {
	input  io.Reader
	output io.Writer
	ansi   bool
	color  bool
	run    func(context.Context, menuAction) error
}

func interactiveTerminal() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stdout.Fd())
}

func launchTerminalMenu(ctx context.Context) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate EgressGuard: %w", err)
	}
	ansi := os.Getenv("TERM") != "dumb"
	_, noColor := os.LookupEnv("NO_COLOR")
	menu := terminalMenu{
		input: os.Stdin, output: os.Stdout, ansi: ansi, color: ansi && !noColor,
		run: func(ctx context.Context, action menuAction) error {
			return executeMenuAction(ctx, executable, action)
		},
	}
	return menu.open(ctx, egressGuardMenu())
}

func executeMenuAction(ctx context.Context, executable string, action menuAction) error {
	program, args := action.program, action.args
	if program == "" {
		program = executable
	}
	if action.privileged && os.Geteuid() != 0 {
		sudo, err := exec.LookPath("sudo")
		if err != nil {
			return fmt.Errorf("this option requires administrator access; reopen EgressGuard as root")
		}
		program, args = sudo, append([]string{"--", program}, args...)
	}
	command := exec.CommandContext(ctx, program, args...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return command.Run()
}

func (m terminalMenu) open(ctx context.Context, root *menuPage) error {
	pages := []*menuPage{root}
	input := bufio.NewScanner(m.input)
	var notice string
	for len(pages) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		page := pages[len(pages)-1]
		m.header(page.title)
		if notice != "" {
			fmt.Fprintf(m.output, "  %s\n\n", m.style("33", notice))
			notice = ""
		}
		m.text(page.description)
		fmt.Fprintln(m.output)
		for index, entry := range page.entries {
			fmt.Fprintf(m.output, "  %s  %s\n     %s\n", m.style("1;96", strconv.Itoa(index+1)), m.style("1", entry.title), entry.description)
		}
		back := "Back"
		if len(pages) == 1 {
			back = "Exit"
		}
		fmt.Fprintf(m.output, "\n  %s  %s\n\n  Choose an option › ", m.style("1;96", "0"), back)
		if !input.Scan() {
			break
		}
		choice, err := strconv.Atoi(strings.TrimSpace(input.Text()))
		switch {
		case err != nil || choice < 0 || choice > len(page.entries):
			notice = "Choose one of the numbers shown."
			pages = pages[:1]
		case choice == 0:
			pages = pages[:len(pages)-1]
		default:
			entry := page.entries[choice-1]
			if entry.page != nil {
				pages = append(pages, entry.page)
				continue
			}
			if !m.runAction(ctx, input, entry) {
				pages = nil
			}
		}
	}
	m.clear()
	return input.Err()
}

func (m terminalMenu) runAction(ctx context.Context, input *bufio.Scanner, entry menuEntry) bool {
	action := entry.action
	m.header(entry.title)
	m.text(action.details)
	fmt.Fprintln(m.output)
	if action.confirm != "" {
		fmt.Fprintf(m.output, "  %s [y/N] ", action.confirm)
		if !input.Scan() {
			return false
		}
		answer := strings.ToLower(strings.TrimSpace(input.Text()))
		if answer != "y" && answer != "yes" {
			return true
		}
		fmt.Fprintln(m.output)
	}

	err := m.run(ctx, action)
	if err != nil {
		fmt.Fprintf(m.output, "\n  %s %v\n", m.style("1;31", "Action did not complete."), err)
	} else {
		fmt.Fprintf(m.output, "\n  %s\n", m.style("1;32", "Action completed."))
	}
	if action.exitOnDone && err == nil {
		fmt.Fprint(m.output, "\n  Press Enter to exit › ")
		input.Scan()
		return false
	}
	fmt.Fprint(m.output, "\n  Press Enter to return › ")
	return input.Scan()
}

func (m terminalMenu) header(title string) {
	m.clear()
	fmt.Fprintf(m.output, "\n  %s  %s\n  %s\n\n  %s\n\n",
		m.style("1;96", "EgressGuard"), m.style("2", version),
		m.style("36", strings.Repeat("─", 42)), m.style("1", title))
}

func (m terminalMenu) text(text string) {
	for _, line := range strings.Split(text, "\n") {
		fmt.Fprintln(m.output, "  "+line)
	}
}

func (m terminalMenu) clear() {
	if m.ansi {
		fmt.Fprint(m.output, "\x1b[2J\x1b[H")
	}
}

func (m terminalMenu) style(code, text string) string {
	if !m.color {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}
