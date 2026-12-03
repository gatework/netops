package term

import "strings"

// ShellCommand formats an argument vector for a POSIX shell. Control characters
// are shown visibly so that a command cannot overwrite the terminal output.
func ShellCommand(args []string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		word := SingleLine(arg)
		if word == "" || strings.ContainsFunc(word, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_@%+=:,./-", r))
		}) {
			word = "'" + strings.ReplaceAll(word, "'", "'\"'\"'") + "'"
		}
		words[i] = word
	}
	return strings.Join(words, " ")
}
