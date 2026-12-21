package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

// stdinGrace is how long a prompt given in arguments waits for stdin to show a first byte.
const stdinGrace = 2 * time.Second

// stdinWarn is when a read that is allowed to wait says it is still waiting.
const stdinWarn = 5 * time.Second

// promptFromStdin is the one rule for every command that takes a prompt in arguments and
// optional context on stdin (ask, second-opinion):
//
//   - no arguments: the prompt is stdin, read to EOF, waiting as long as it takes;
//   - arguments: stdin is context only if its first byte arrives within grace, then it is
//     read to EOF. A pipe that stays silent (a background job's inherited stdin never
//     closes: 2026-12-20 five runs lost 40 min, 2026-12-21 one 7.5 h) is ignored, with one
//     line on warn. A lone "-" among the arguments forces the wait (slow producer:
//     `cargo test 2>&1 | swarm ask - "why"`).
//
// A terminal is never read. It returns the prompt: args joined, then stdin below it.
func promptFromStdin(in io.Reader, isTTY bool, args []string, grace time.Duration, warn io.Writer) (string, error) {
	force := slices.Contains(args, "-")
	if force {
		args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "-" })
	}
	prompt := strings.Join(args, " ")
	if isTTY || in == nil {
		return prompt, nil
	}
	wait := len(args) == 0 || force
	type chunk struct {
		b   []byte
		err error
	}
	first := make(chan chunk, 1)
	go func() {
		buf := make([]byte, 32<<10)
		n, err := in.Read(buf)
		first <- chunk{buf[:n], err}
	}()
	var c chunk
	if wait {
		warnAfter := time.AfterFunc(stdinWarn, func() {
			fmt.Fprintln(warn, "swarm ask: still waiting for stdin to close (no prompt in arguments; give one, or close stdin)")
		})
		c = <-first
		warnAfter.Stop()
	} else {
		select {
		case c = <-first:
		case <-time.After(grace):
			fmt.Fprintf(warn, "swarm ask: stdin silent for %s, ignored; using the prompt in arguments (put \"-\" among them to wait for stdin)\n", grace)
			return prompt, nil
		}
	}
	data := c.b
	if c.err == nil {
		rest, err := io.ReadAll(io.LimitReader(in, 4<<20-int64(len(data))))
		if err != nil {
			return "", err
		}
		data = append(data, rest...)
	} else if c.err != io.EOF {
		return "", c.err
	}
	if s := strings.TrimSpace(string(data)); s != "" {
		prompt = strings.TrimSpace(prompt + "\n\n" + s)
	}
	return prompt, nil
}

func stdinIsTTY() bool {
	st, err := os.Stdin.Stat()
	return err != nil || st.Mode()&os.ModeCharDevice != 0
}
