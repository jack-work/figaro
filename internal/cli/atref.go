package cli

var refSigil byte = '@'

func SetRefSigil(s string) {
	if len(s) == 1 && (s[0] == '@' || s[0] == ':') {
		refSigil = s[0]
	}
}
