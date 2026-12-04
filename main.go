// Package main is the entry point for the ukeeper-readability service
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	log "github.com/go-pkgz/lgr"
	"github.com/jessevdk/go-flags"
	"github.com/sashabaranov/go-openai"

	"github.com/ukeeper/ukeeper-readability/datastore"
	"github.com/ukeeper/ukeeper-readability/extractor"
	"github.com/ukeeper/ukeeper-readability/rest"
)

var revision string

var opts struct {
	Address     string            `long:"address" env:"UKEEPER_ADDRESS" default:"" description:"listening address"`
	Port        int               `long:"port" env:"UKEEPER_PORT" default:"8080" description:"port"`
	FrontendDir string            `long:"frontend-dir" env:"FRONTEND_DIR" default:"/srv/web" description:"directory with frontend templates and static/ directory for static assets"`
	Credentials map[string]string `long:"creds" env:"CREDS" description:"credentials for protected calls (POST, DELETE /rules)"`
	Token       string            `long:"token" env:"UKEEPER_TOKEN" description:"token for API endpoint auth"`
	MongoURI    string            `short:"m" long:"mongo-uri" env:"MONGO_URI" required:"true" description:"MongoDB connection string"`
	MongoDelay  time.Duration     `long:"mongo-delay" env:"MONGO_DELAY" default:"0" description:"mongo initial delay"`
	MongoDB     string            `long:"mongo-db" env:"MONGO_DB" default:"ureadability" description:"mongo database name"`
	CFAccountID string            `long:"cf-account-id" env:"CF_ACCOUNT_ID" description:"Cloudflare account ID for Browser Rendering API"`
	CFAPIToken  string            `long:"cf-api-token" env:"CF_API_TOKEN" description:"Cloudflare API token with Browser Rendering Edit permission"`
	CFRouteAll  bool              `long:"cf-route-all" env:"CF_ROUTE_ALL" description:"route every request through Cloudflare Browser Rendering (requires cf-account-id and cf-api-token)"`
	CFFallback  bool              `long:"cf-fallback" env:"CF_FALLBACK" description:"retry a page through Cloudflare Browser Rendering when the direct fetch is refused with 403 or 429 (requires cf-account-id and cf-api-token)"`
	Debug       bool              `long:"dbg" env:"DEBUG" description:"debug mode"`

	OpenAI struct {
		APIKey           string `long:"api-key" env:"API_KEY" description:"OpenAI API key, enables article summaries"`
		Model            string `long:"model" env:"MODEL" default:"gpt-6-luna" description:"OpenAI model"`
		SummaryPrompt    string `long:"summary-prompt" env:"SUMMARY_PROMPT" description:"custom system prompt for summaries"`
		MaxContentLength int    `long:"max-content-length" env:"MAX_CONTENT_LENGTH" default:"10000" description:"max characters of article text sent for summarizing (0 for no limit)"`
	} `group:"openai" namespace:"openai" env-namespace:"OPENAI"`
}

func main() {
	if _, err := flags.Parse(&opts); err != nil {
		os.Exit(1)
	}
	var options []log.Option
	if opts.Debug {
		options = []log.Option{log.Debug, log.CallerFile}
	}
	options = append(options, log.Msec, log.LevelBraces)
	log.Setup(options...)

	log.Printf("[INFO] started ukeeper-readability service %s", revision)
	db, err := datastore.New(opts.MongoURI, opts.MongoDB, opts.MongoDelay)
	if err != nil {
		log.Fatalf("[ERROR] can't connect to mongo %v", err)
	}
	stores := db.GetStores()

	// default retriever is always HTTP; CF is optional and, when configured, acts as a
	// second retriever available for per-rule routing or global route-all.
	httpRetriever := &extractor.HTTPRetriever{Timeout: 30 * time.Second}
	var cfRetriever extractor.Retriever
	if opts.CFAccountID != "" && opts.CFAPIToken != "" {
		cfRetriever = &extractor.CloudflareRetriever{
			AccountID:  opts.CFAccountID,
			APIToken:   opts.CFAPIToken,
			Timeout:    30 * time.Second,
			MaxRetries: extractor.CFDefaultMaxRetries,
		}
		switch {
		case opts.CFRouteAll:
			log.Printf("[INFO] Cloudflare Browser Rendering enabled, account=%s, mode=route-all", opts.CFAccountID)
		case opts.CFFallback:
			log.Printf("[INFO] Cloudflare Browser Rendering enabled, account=%s, mode=per-rule and fallback on 403/429", opts.CFAccountID)
		default:
			log.Printf("[INFO] Cloudflare Browser Rendering enabled, account=%s, mode=per-rule", opts.CFAccountID)
		}
	} else {
		if opts.CFAccountID != "" || opts.CFAPIToken != "" {
			log.Print("[WARN] both --cf-account-id and --cf-api-token must be set for Cloudflare Browser Rendering; disabling Cloudflare routing")
		}
		if opts.CFRouteAll {
			log.Print("[WARN] --cf-route-all is set but Cloudflare credentials are not configured; routing through default HTTP retriever")
		}
		if opts.CFFallback {
			log.Print("[WARN] --cf-fallback is set but Cloudflare credentials are not configured; no fallback")
		}
		log.Print("[INFO] using default HTTP retriever")
	}

	srv := rest.Server{
		Readability: extractor.UReadability{
			TimeOut:     30 * time.Second,
			SnippetSize: 300,
			Rules:       stores.Rules,
			Retriever:   httpRetriever,
			CFRetriever: cfRetriever,
			CFRouteAll:  opts.CFRouteAll,
			CFFallback:  opts.CFFallback,

			OpenAIModel:      opts.OpenAI.Model,
			SummaryPrompt:    opts.OpenAI.SummaryPrompt,
			MaxContentLength: opts.OpenAI.MaxContentLength,
			Summaries:        stores.Summaries,
		},
		Token:       opts.Token,
		Credentials: opts.Credentials,
		Version:     revision,
	}

	if opts.OpenAI.APIKey != "" {
		srv.Readability.OpenAI = openai.NewClient(opts.OpenAI.APIKey)
		log.Printf("[INFO] OpenAI summaries enabled, model=%s", opts.OpenAI.Model)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = srv.Run(ctx, opts.Address, opts.Port, opts.FrontendDir)
	stop()
	if err != nil {
		log.Fatalf("[ERROR] %v", err)
	}
}
