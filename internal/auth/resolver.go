package auth

type TokenResolver interface {
	Resolve() (string, error)

	Invalidate(token string) error
}
