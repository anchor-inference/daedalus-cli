package secrets

import (
	"runtime"
	"strings"
)

// Note tells the model which secrets there are and how it uses one. Empty without any.
func Note(list []Secret) string {
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Secrets\n\nThe person keeps these values for your commands. You do not see them:\n")
	for _, s := range list {
		b.WriteString("- $" + s.Variable())
		if s.Description != "" {
			b.WriteString(": " + s.Description)
		}
		b.WriteByte('\n')
	}
	example := list[0].Variable()
	b.WriteString("\nWrite the variable in the command, in double quotes: only the process of a command that names it has the value. A program that expects another name gets it as TOKEN=\"$" + example + "\" ./deploy.sh.")
	if runtime.GOOS == "windows" {
		b.WriteString(" In PowerShell it is $env:" + example + ".")
	}
	b.WriteString(" In what you get to read, «secret:name» stands where the value was; that is no value and works nowhere. " +
		"Give a secret only to what it is for: never print it in another form, write it into a file of the project or send it elsewhere. A subagent does not know of these; tell it the variable it needs.\n")
	return b.String()
}
