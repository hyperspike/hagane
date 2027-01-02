// Command hagane-licence makes Hagane's licence keys and signs licences
// with them (docs/design/shipping.md, decision 7). It isn't shipped, and
// the private keys it makes never enter the repo:
//
//	hagane-licence keygen <id> <file>   a new key: the private half to file
//	                                    (mode 0600), the public half printed for
//	                                    internal/licence's Keys
//	hagane-licence sign -key <file> -id <id> -customer <name> -seats <n>
//	                    [-starts 2027-01-01] (-expires 2028-01-01 | -days 365) [-notes ...]
//	hagane-licence verify <file|->     check a licence against this build's keys
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/licence"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "hagane-licence:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: hagane-licence keygen <id> <file> | sign -key <file> -id <id> ... | verify <file|->")
	}
	switch args[0] {
	case "keygen":
		if len(args) != 3 {
			return errors.New("usage: hagane-licence keygen <id> <file>")
		}
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(args[2], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G703 -- the key file the operator names on the command line, created 0600
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(f, base64.RawURLEncoding.EncodeToString(priv.Seed())); err != nil {
			return errors.Join(err, f.Close())
		}
		if err := f.Close(); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%q: mustKey(%q),\n", args[1], base64.RawURLEncoding.EncodeToString(pub))
		return err
	case "sign":
		fs := flag.NewFlagSet("sign", flag.ContinueOnError)
		keyFile := fs.String("key", "", "the private key's file, from keygen")
		id := fs.String("id", "", "the key's id")
		customer := fs.String("customer", "", "who the licence is for")
		seats := fs.Int("seats", 0, "how many people")
		starts := fs.String("starts", "", "first day (YYYY-MM-DD, default today)")
		expires := fs.String("expires", "", "the day it expires (YYYY-MM-DD)")
		days := fs.Int("days", 0, "or how many days it runs")
		notes := fs.String("notes", "", "shown to the customer's owners")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		seed, err := os.ReadFile(*keyFile)
		if err != nil {
			return err
		}
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(string(seed)))
		if err != nil || len(b) != ed25519.SeedSize {
			return errors.New("not a key from keygen")
		}
		now := time.Now().UTC().Truncate(time.Second)
		start := now.Truncate(24 * time.Hour)
		if *starts != "" {
			if start, err = time.Parse(time.DateOnly, *starts); err != nil {
				return err
			}
		}
		var exp time.Time
		switch {
		case *expires != "" && *days == 0:
			if exp, err = time.Parse(time.DateOnly, *expires); err != nil {
				return err
			}
		case *expires == "" && *days > 0:
			exp = start.AddDate(0, 0, *days)
		default:
			return errors.New("give -expires or -days")
		}
		file, err := licence.Sign(licence.Payload{ID: uuid.New(), Customer: *customer, Issued: now, Starts: start,
			Expires: exp, Seats: *seats, Notes: *notes}, *id, ed25519.NewKeyFromSeed(b))
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, file)
		return err
	case "verify":
		if len(args) != 2 {
			return errors.New("usage: hagane-licence verify <file|->")
		}
		var raw []byte
		var err error
		if args[1] == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(args[1]) // #nosec G703 -- the licence file the operator names on the command line
		}
		if err != nil {
			return err
		}
		l, err := licence.Parse(raw, licence.Keys)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s: %s, %d seats, %s to %s (key %s)\n", l.ID, l.Customer, l.Seats,
			l.Starts.Format(time.DateOnly), l.Expires.Format(time.DateOnly), l.Key)
		return err
	}
	return fmt.Errorf("unknown command %q", args[0])
}
