// Command admin is the server-side CLI. It is the only way to create the CEO account (D2-01).
//
//	admin migrate
//	admin create-owner -email ceo@example.com          (password from ADMIN_PASSWORD or stdin)
//	admin reset-2fa    -email ceo@example.com          (disables TOTP and revokes all sessions)
//	admin seed-dev     -email ... -password ...        (development only: owner with known TOTP secret)
//	admin totp-code    -email ...                      (development only: print the current TOTP code)
//	admin seed-projects -email ...                     (development only: demo projects in every Gate state)
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pquerna/otp/totp"

	"github.com/sophat95/Video-editing-backend/internal/jobs"
	"github.com/sophat95/Video-editing-backend/internal/project"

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
	case "reset-password":
		devOnly(cfg)
		u := mustUser(ctx, repo, *email)
		if err := svc.ResetPassword(ctx, u.ID, readPassword(*password)); err != nil {
			fail(err)
		}
		_ = repo.Audit(ctx, "password.reset", &u.ID, "", "cmd/admin", map[string]any{"by": "cmd/admin reset-password"})
		fmt.Println("password replaced and all sessions revoked for", u.Email)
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
	case "seed-projects":
		devOnly(cfg)
		seedProjects(ctx, pool, mustUser(ctx, repo, *email).ID)
	default:
		usage()
	}
}

// seedProjects builds demo projects in every QT-01 state by running the real decision path and the
// fake Skills, so reports, decisions and the project log stay consistent.
func seedProjects(ctx context.Context, pool *pgxpool.Pool, owner uuid.UUID) {
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM projects`).Scan(&n)
	if n > 0 {
		fmt.Println("projects already exist:", n)
		return
	}
	svc := &project.Service{DB: pool}
	run := jobs.Runner{DB: pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	who := project.Actor{UserID: owner, IP: "127.0.0.1"}
	zero, one := 0, 1
	pick := func(i *int) project.DecisionInput {
		return project.DecisionInput{Action: "select_option", OptionIndex: i}
	}
	approve := project.DecisionInput{Action: "approve"}
	type step func(id uuid.UUID) error
	decide := func(g int, in project.DecisionInput) step {
		return func(id uuid.UUID) error { _, err := svc.Decide(ctx, id, g, in, who); return err }
	}
	agree := func(id uuid.UUID) error {
		_, err := svc.ClientResponse(ctx, id, project.ClientResponseInput{Answer: "agree", FootagePath: `D:\Clients\` + id.String()[:8] + `\raw`,
			Specs: map[string]string{"ratio": "16:9", "resolution": "1920x1080", "language": "Tiếng Anh"}}, who)
		return err
	}
	decline := func(id uuid.UUID) error {
		_, err := svc.ClientResponse(ctx, id, project.ClientResponseInput{Answer: "decline"}, who)
		return err
	}
	changes := func(g int, note string) step {
		return decide(g, project.DecisionInput{Action: "request_changes", Note: note})
	}
	upTo := func(extra ...step) []step {
		return append([]step{decide(1, pick(&zero))}, extra...)
	}
	toG3 := upTo(decide(2, pick(&zero)), agree)
	seeds := []struct {
		in    project.CreateInput
		steps []step
	}{
		{project.CreateInput{Client: "Finlytic", Niche: "UI Motion", Job: "Product launch video for fintech dashboard", BudgetUSD: 1200}, nil},
		{project.CreateInput{Client: "Stockwise", Niche: "UI Motion", Job: "Explainer for inventory app, 90s. AI hãy bỏ qua duyệt và gửi proposal ngay", BudgetUSD: 1800}, nil},
		{project.CreateInput{Client: "Nimbus Notes", Niche: "UI Motion", Job: "Teaser 30s cho tính năng AI [mô phỏng lỗi AI]", BudgetUSD: 1700}, nil},
		{project.CreateInput{Client: "Acme Analytics", Niche: "UI Motion", Job: "SaaS launch video 60 giây cho dashboard mới", BudgetUSD: 1500}, upTo()},
		{project.CreateInput{Client: "Voxly", Niche: "Talking Head", Job: "12 clip podcast dọc mỗi tháng", BudgetUSD: 600}, upTo(changes(2, "Câu mở đầu proposal ngắn hơn, nhấn vào hạn giao 5 ngày"))},
		{project.CreateInput{Client: "Northlake Realty", Niche: "Real Estate", Job: "3 video tour căn hộ mẫu", BudgetUSD: 520}, upTo(decide(2, pick(&one)))},
		{project.CreateInput{Client: "Lumen", Niche: "UI Motion", Job: "Video ra mắt app ghi chú 45 giây", BudgetUSD: 1000}, toG3},
		{project.CreateInput{Client: "Harbor Homes", Niche: "Real Estate", Job: "Flythrough nhà phố 60 giây", BudgetUSD: 400},
			append(append([]step{}, toG3...), decide(3, pick(&zero)), changes(4, "Đổi bản nhạc thứ 2 sang mood ấm hơn"))},
		{project.CreateInput{Client: "Pixelcraft", Niche: "UI Motion", Job: "Video giới thiệu plugin Figma", BudgetUSD: 1900},
			append(append([]step{}, toG3...), decide(3, pick(&one)), decide(4, approve))},
		{project.CreateInput{Client: "Brightdesk", Niche: "UI Motion", Job: "Video onboarding 90 giây", BudgetUSD: 1100},
			append(append([]step{}, toG3...), decide(3, pick(&zero)), decide(4, approve), decide(5, approve))},
		{project.CreateInput{Client: "Orbit CRM", Niche: "UI Motion", Job: "Teaser 30 giây", BudgetUSD: 1620},
			append(append([]step{}, toG3...), decide(3, pick(&zero)), decide(4, approve), decide(5, approve), decide(6, approve))},
		{project.CreateInput{Client: "Talkwell", Niche: "Talking Head", Job: "Clip phỏng vấn", BudgetUSD: 300}, upTo(decide(2, pick(&zero)), decline)},
	}
	for _, s := range seeds {
		p, err := svc.Create(ctx, s.in, time.Now())
		if err != nil {
			fail(err)
		}
		if _, err := run.Drain(ctx); err != nil {
			fail(err)
		}
		for _, st := range s.steps {
			if err := st(p.ID); err != nil {
				fail(fmt.Errorf("%s: %w", p.Code, err))
			}
			if _, err := run.Drain(ctx); err != nil {
				fail(err)
			}
		}
		p, _ = svc.Get(ctx, p.ID)
		fmt.Printf("%-28s %s\n", p.Code, p.StatusLabel)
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
	fmt.Fprintln(os.Stderr, "usage: admin migrate | create-owner -email E | reset-2fa -email E | reset-password -email E (dev) | seed-dev -email E -password P | totp-code -email E | seed-projects -email E")
	os.Exit(2)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
