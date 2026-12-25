//go:build !unix

package uploads

func lockQueueDir(string) (func(), error) {
	return func() {}, nil
}
