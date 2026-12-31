package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/identity"
)

type identityFlags struct{ key, pub, ttl string }

func addIdentityFlags(f *flag.FlagSet) *identityFlags {
	var i identityFlags
	f.StringVar(&i.key, "turn-identity-key-file", os.Getenv("TERRACE_TURN_IDENTITY_KEY_FILE"), "PKCS#8 turn signing key (default under data-dir)")
	f.StringVar(&i.pub, "turn-identity-pub-file", os.Getenv("TERRACE_TURN_IDENTITY_PUB_FILE"), "PKIX turn verification key (default under data-dir)")
	ttl, ok := os.LookupEnv("TERRACE_TURN_IDENTITY_TTL")
	if !ok {
		ttl = "15m"
	}
	f.StringVar(&i.ttl, "turn-identity-ttl", ttl, "turn credential lifetime (1m to 2h)")
	return &i
}

func (i identityFlags) open(dir string) (*identity.Signer, error) {
	ttl, err := time.ParseDuration(i.ttl)
	if err != nil {
		return nil, errors.New("invalid turn identity TTL")
	}
	if i.key == "" {
		i.key = filepath.Join(dir, identity.KeyFile)
	}
	if i.pub == "" {
		i.pub = filepath.Join(dir, identity.PubFile)
	}
	return identity.Open(i.key, i.pub, ttl)
}

func runIdentity(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "public-key" {
		return errors.New("usage: terrace identity public-key [--data-dir DIR | --key-file FILE] [--format pem|jwks]")
	}
	f := flag.NewFlagSet("terrace identity public-key", flag.ContinueOnError)
	dir := f.String("data-dir", "", "Terrace data directory")
	key := f.String("key-file", "", "PKCS#8 turn signing key")
	format := f.String("format", "pem", "pem or jwks")
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *dir != "" && *key != "" {
		return errors.New("specify only --data-dir or --key-file")
	}
	if *dir == "" && *key == "" {
		*dir = config.LoadSettings().DataDir
		*key = os.Getenv("TERRACE_TURN_IDENTITY_KEY_FILE")
	}
	if *key == "" {
		*key = filepath.Join(*dir, identity.KeyFile)
	}
	pub, err := identity.ReadPublic(*key)
	if err != nil {
		return err
	}
	data, err := identity.Export(pub, *format)
	if err != nil {
		return err
	}
	if *format == "jwks" {
		_, err = fmt.Fprintln(out, string(data))
	} else {
		_, err = out.Write(data)
	}
	return err
}
