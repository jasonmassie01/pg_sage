package notify

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/pg-sage/sidecar/internal/crypto"
)

type envelope struct {
	Version int       `json:"v"`
	Saved   time.Time `json:"saved_at"`
	Salt    []byte    `json:"salt"`
	Sealed  string    `json:"sealed"`
}

// The control database's KDF salt is unavailable during an outage. Use
// a local salt, a separate key and the control identity as associated data.
type localBook struct {
	dir, scope string
	keys       *crypto.Keyring
	salt       []byte
}

func openLocalBook(dir, pass, scope string) (localBook, error) {
	var b localBook
	if dir == "" || pass == "" {
		return b, nil
	}
	b.dir = filepath.Join(dir, "reach")
	b.scope = scope
	if err := os.MkdirAll(b.dir, 0700); err != nil {
		return b, err
	}
	info, err := os.Lstat(b.dir)
	if err != nil || !info.IsDir() {
		return b, errors.New("invalid reach directory")
	}
	var box envelope
	raw, err := os.ReadFile(filepath.Join(b.dir, "routes.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		b.salt, err = crypto.NewKDFSalt()
	case err == nil:
		if json.Unmarshal(raw, &box) != nil || len(box.Salt) != crypto.KDFSaltSize {
			return b, errors.New("invalid route envelope")
		}
		b.salt = box.Salt
	}
	if err != nil {
		return b, err
	}
	b.keys, err = crypto.NewKeyring(crypto.DeriveKey(pass, b.salt))
	return b, err
}

func (b localBook) load(name string, target any) error {
	if b.keys == nil {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(b.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var box envelope
	if json.Unmarshal(raw, &box) != nil || box.Version != 1 || !crypto.IsSealed(box.Sealed) {
		return errors.New("invalid reach cache")
	}
	data, _, err := b.keys.Open(box.Sealed, "pg_sage:reach:v1:"+b.scope+":"+name)
	if err != nil {
		return errors.New("cannot unseal the reach cache")
	}
	return json.Unmarshal([]byte(data), target)
}

func (b localBook) save(name string, value any) error {
	if b.keys == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	secret, err := b.keys.Seal(string(raw), "pg_sage:reach:v1:"+b.scope+":"+name)
	if err != nil {
		return err
	}
	enc, err := json.Marshal(envelope{1, time.Now().UTC(), b.salt, secret})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(b.dir, ".reach-")
	if err != nil {
		return err
	}
	if _, err = f.Write(enc); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); closeErr != nil {
		err = errors.Join(err, closeErr)
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(b.dir, name))
	}
	if err != nil {
		if cleanup := os.Remove(f.Name()); cleanup != nil && !errors.Is(cleanup, os.ErrNotExist) {
			return errors.Join(err, cleanup)
		}
	}
	return err
}
