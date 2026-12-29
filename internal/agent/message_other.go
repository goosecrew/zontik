//go:build !windows

package agent

import "errors"

func ShowMessage(string, uint32) error {
	return errors.New("поддерживается только Windows")
}
