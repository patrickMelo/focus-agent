package main

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

// shellName is the shell commands run in: bash when the machine has it,
// since models write bash, and sh otherwise.
func shellName() string {
	if _, err := exec.LookPath("bash"); err == nil {
		return "bash"
	}

	return "sh"
}

// shellProcess returns the command to run in the project directory.
func shellProcess(ctx context.Context, projectDirectory, command string) *exec.Cmd {
	return programProcess(ctx, projectDirectory, []string{shellName(), "-c", command})
}

// programProcess returns the program and its arguments, run in the project
// directory as the user, with the user's environment. It gets a session of
// its own, so it cannot type into Focus's terminal, and with it a process
// group of its own, so that stopping it also stops everything it started.
// Wait for it with waitProcess, never Wait alone: a program that ends by
// itself, as one asked politely to stop does, leaves what it started
// running, and a cancelled context then no longer reaches them.
// The program itself is killed when Focus ends, even when Focus is killed
// or crashes; what it started then lives on unless it ends with it.
func programProcess(ctx context.Context, projectDirectory string, program []string) *exec.Cmd {
	process := exec.CommandContext(ctx, program[0], program[1:]...)
	process.Dir = projectDirectory
	process.Env = os.Environ()
	process.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}

	process.Cancel = func() error {
		return syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
	}

	return process
}

// waitProcess waits for a program from programProcess to end, then ends
// what it left running in its group. The group's number cannot go to
// another group while one of its members lives, so the kill reaches only
// what the program started. It waits for the program as long as Wait does,
// so a program that takes its time to end politely is not cut short.
func waitProcess(process *exec.Cmd) error {
	err := process.Wait()

	if process.Process != nil {
		syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
	}

	return err
}
