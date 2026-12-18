// Command shot takes pictures of a terminal program: it runs the program in a pseudo-terminal, plays
// a script of keys on its standard input and saves the screen where the script says so.
//
//	shot -out shots -- ./demo -cwd /work/project <<EOF
//	wait ? for shortcuts
//	type explain the store
//	key enter
//	wait done
//	shot answer
//	EOF
//
// Each picture is an HTML page; with CHROMIUM naming a browser it is a PNG as well.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/tui/ptytest"
)

func main() {
	cols := flag.Int("cols", 100, "columns")
	rows := flag.Int("rows", 34, "rows")
	out := flag.String("out", ".", "folder the pictures go to")
	light := flag.Bool("light", false, "a light terminal")
	flag.Parse()
	if err := play(*cols, *rows, *out, *light, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func play(cols, rows int, out string, light bool, command []string) error {
	if len(command) == 0 {
		return fmt.Errorf("no program to run")
	}
	background, foreground := "#16171b", "#e6e6e6"
	if light {
		background, foreground = "#fbfbfa", "#1b1b1b"
	}
	term, err := ptytest.Start(nil, exec.Command(command[0], command[1:]...), cols, rows)
	if err != nil {
		return err
	}
	defer term.Close()
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		verb, rest, _ := strings.Cut(lines.Text(), " ")
		switch verb {
		case "", "#":
		case "type":
			err = term.Write(rest)
		case "paste":
			err = term.Paste(strings.ReplaceAll(rest, `\n`, "\n"))
		case "key":
			for _, k := range strings.Fields(rest) {
				// A pause between keys: escape followed at once by a letter is one alt-chord.
				if err = term.Keys(k); err != nil {
					break
				}
				time.Sleep(60 * time.Millisecond)
			}
		case "wait":
			err = term.WaitFor(rest, 20*time.Second)
		case "sleep":
			var d time.Duration
			if d, err = time.ParseDuration(rest); err == nil {
				time.Sleep(d)
			}
		case "resize":
			var c, r int
			if _, err = fmt.Sscan(rest, &c, &r); err == nil {
				cols, rows = c, r
				err = term.Resize(c, r)
			}
		case "raw":
			var s string
			if s, err = strconv.Unquote(`"` + rest + `"`); err == nil {
				err = term.Write(s)
			}
		case "text":
			fmt.Println(term.Screen())
		case "shot":
			time.Sleep(150 * time.Millisecond)
			err = save(term, filepath.Join(out, rest), background, foreground, cols, rows)
		default:
			err = fmt.Errorf("unknown step %q", verb)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", lines.Text(), err)
		}
	}
	return lines.Err()
}

func save(term *ptytest.Term, path, background, foreground string, cols, rows int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path+".html", []byte(term.HTML(background, foreground)), 0o644); err != nil {
		return err
	}
	browser := os.Getenv("CHROMIUM")
	if browser == "" {
		return nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	cmd := exec.Command(browser, "--headless", "--no-sandbox", "--disable-gpu", "--hide-scrollbars",
		fmt.Sprintf("--window-size=%d,%d", cols*9+24, rows*19+24), "--screenshot="+absolute+".png", "file://"+absolute+".html")
	if said, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, said)
	}
	return nil
}
