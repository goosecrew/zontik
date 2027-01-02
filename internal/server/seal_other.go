//go:build !windows

package server

import "errors"

// canSeal: без ключа Windows хранить пароль обратимо негде, поэтому показать его
// в панели такой сервер не может.
const canSeal = false

var errNoSeal = errors.New("показ пароля и кода работает только на сервере под Windows")

func seal(string) (string, error)   { return "", errNoSeal }
func unseal(string) (string, error) { return "", errNoSeal }
