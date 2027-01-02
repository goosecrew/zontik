package server

import (
	"encoding/base64"
	"unsafe"

	"golang.org/x/sys/windows"
)

// canSeal: сервер умеет хранить пароль и код так, чтобы потом показать их в панели.
const canSeal = true

var sealEntropy = []byte("zontik-panel-secrets-v1")

func blob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

// seal шифрует строку ключом этого компьютера (DPAPI). Базу, скопированную на
// другой компьютер или в резервную копию, так не прочитать.
func seal(plain string) (string, error) {
	var out windows.DataBlob
	err := windows.CryptProtectData(blob([]byte(plain)), nil, blob(sealEntropy), 0, nil,
		windows.CRYPTPROTECT_LOCAL_MACHINE|windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	if err != nil {
		return "", err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return base64.StdEncoding.EncodeToString(unsafe.Slice(out.Data, out.Size)), nil
}

func unseal(sealed string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", err
	}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(blob(raw), nil, blob(sealEntropy), 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return "", err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return string(unsafe.Slice(out.Data, out.Size)), nil
}
