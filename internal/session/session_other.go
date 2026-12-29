//go:build !windows

package session

import "errors"

func Active() ([]Session, error) {
	return nil, errors.New("поддерживается только Windows")
}
