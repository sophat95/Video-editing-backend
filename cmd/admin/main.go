// Command admin is the server-side CLI. It is the only way to create the CEO account (D2-01).
//
//	admin migrate
//	admin create-owner -email ceo@example.com          (password from ADMIN_PASSWORD or stdin)
//	admin reset-2fa    -email ceo@example.com          (disables TOTP and revokes all sessions)
//	admin seed-dev     -email ... -password ...        (development only: owner with known TOTP secret)
//	admin totp-code    -email ...                      (development only: print the current TOTP code)
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pquerna/otp/totp"

	"github.com/sophat95/Video-editing-backend/internal/auth"
	"github.com/sophat95/Video-editing-backend/internal/platform/config"
	"github.com/sophat95/Video-editing-backend/internal/platform/db"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cfg, err := config.Load()
	if err != nil {
		fail(err)
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		fail(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		fail(err)
	}
	repo := auth.Repo{DB: pool}
	svc := &auth.Service{Repo: repo, EncKey: cfg.TOTPEncKey}

	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	email := fs.String("email", "", "owner email")
	password := fs.String("password", "", "password (dev only; prefer ADMIN_PASSWORD or stdin)")
	_ = fs.Parse(os.Args[2:])

	switch os.Args[1] {
	case "migrate":
		fmt.Println("migrations applied")
	case "create-owner":
		pw := readPassword(*password)
		id, err := svc.CreateOwner(ctx, *email, pw)
		if err != nil {
			fail(err)
		}
		fmt.Println("owner created:", id)
	case "reset-2fa":
		u := mustUser(ctx, repo, *email)
		if err := repo.ResetTOTP(ctx, u.ID); err != nil {
			fail(err)
		}
		_ = repo.Audit(ctx, "mfa.disabled", &u.ID, "", "cmd/admin", map[string]any{"by": "cmd/admin reset-2fa"})
		fmt.Println("2FA disabled and all sessions revoked for", u.Email)
	case "seed-dev":
		devOnly(cfg)
		seedDev(ctx, cfg, svc, repo, *email, readPassword(*password))
	case "totp-code":
		devOnly(cfg)
		u := mustUser(ctx, repo, *email)
		if u.TOTPSecretEnc == nil {
			fail(fmt.Errorf("2FA not set up for %s", u.Email))
		}
		secret, err := auth.Decrypt(cfg.TOTPEncKey, *u.TOTPSecretEnc)
		if err != nil {
			fail(err)
		}
		code, _ := totp.GenerateCode(secret, time.Now())
		fmt.Println(code)
	default:
		usage()
	}
}

// seedDev creates the dev owner with 2FA already enabled, prints the TOTP secret and recovery codes.
func seedDev(ctx context.Context, cfg config.Config, svc *auth.Service, repo auth.Repo, email, pw string) {
	if u, _ := repo.UserByEmail(ctx, email); u != nil {
		fmt.Println("dev owner already exists:", u.Email)
		return
	}
	id, err := svc.CreateOwner(ctx, email, pw)
	if err != nil {
		fail(err)
	}
	k, err := totp.Generate(totp.GenerateOpts{Issuer: auth.TOTPIssuer, AccountName: email})
	if err != nil {
		fail(err)
	}
	enc, err := auth.Encrypt(cfg.TOTPEncKey, k.Secret())
	if err != nil {
		fail(err)
	}
	if err := repo.SetTOTPSecret(ctx, id, enc); err != nil {
		fail(err)
	}
	codes, hashes := make([]string, 8), make([]string, 8)
	for i := range codes {
		codes[i], _ = auth.NewRecoveryCode()
		hashes[i] = auth.SHA256Hex(codes[i])
	}
	if err := repo.EnableTOTP(ctx, id, hashes); err != nil {
		fail(err)
	}
	fmt.Printf("dev owner: %s\ntotp secret: %s\notpauth: %s\nrecovery codes: %s\n", email, k.Secret(), k.URL(), strings.Join(codes, " "))
}

func devOnly(cfg config.Config) {
	if cfg.IsProduction() {
		fail(fmt.Errorf("this command is disabled when APP_ENV=production"))
	}
}

func mustUser(ctx context.Context, repo auth.Repo, email string) *auth.User {
	u, err := repo.UserByEmail(ctx, email)
	if err != nil {
		fail(err)
	}
	if u == nil {
		fail(fmt.Errorf("no user with email %q", email))
	}
	return u
}

func readPassword(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if v := os.Getenv("ADMIN_PASSWORD"); v != "" {
		return v
	}
	fmt.Fprint(os.Stderr, "password: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: admin migrate | create-owner -email E | reset-2fa -email E | seed-dev -email E -password P | totp-code -email E")
	os.Exit(2)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
