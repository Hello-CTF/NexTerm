//go:build darwin

package supervisor

// helperProcessExecutable reports the executable a helper process runs, so a failed replacement can start it again.
func helperProcessExecutable(pid int) (string, error) {
	record, err := helperProcessArgs(pid)
	if err != nil {
		return "", err
	}
	return procargsExecutable(record)
}
