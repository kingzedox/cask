package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cask/internal/codegen"
	"cask/internal/parser"
	"cask/internal/rpc"
	"cask/internal/server"
)

const version = "0.1.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	var err error
	switch os.Args[1] {
	case "gen":
		err = runGen(os.Args[2:])
	case "inspect":
		err = runInspect(os.Args[2:])
	case "eval":
		err = runEval(os.Args[2:])
	case "render":
		err = runRender(os.Args[2:])
	case "serve":
		err = runServe(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("cask %s\n", version)
		return
	case "help", "-h", "--help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func runGen(args []string) error {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	rpcURL := fs.String("rpc", envOr("CASK_RPC", rpc.DefaultOnyxRPC), "RPC endpoint URL (comma-separated fallbacks allowed)")
	gnowebURL := fs.String("gnoweb", envOr("CASK_GNOWEB", rpc.DefaultOnyxGnoweb), "gnoweb fallback URL")
	localDir := fs.String("local", "", "read .gno files from local directory instead of RPC")
	outDir := fs.String("out", "./generated", "output directory for generated files")
	sdkImport := fs.String("sdk-import", "@cask/sdk", "import path for @cask/sdk runtime")
	withHooks := fs.Bool("hooks", true, "generate React hooks.tsx alongside client.ts")
	writeSchema := fs.Bool("schema", false, "also write schema.json")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cask gen [flags] <realm_path>")
	}
	pkgPath := fs.Arg(0)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	files, err := loadSourceFiles(ctx, pkgPath, *localDir, *rpcURL, *gnowebURL)
	if err != nil {
		return err
	}

	schema, err := parser.ParseFiles(pkgPath, files)
	if err != nil {
		return err
	}

	out := codegen.Generate(schema, codegen.Options{
		SDKImportPath: *sdkImport,
		GenerateHooks: *withHooks,
	})

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	clientPath := filepath.Join(*outDir, "client.ts")
	if err := os.WriteFile(clientPath, []byte(out.ClientTS), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", clientPath, err)
	}
	fmt.Printf("wrote %s\n", clientPath)

	if *withHooks && out.HooksTSX != "" {
		hooksPath := filepath.Join(*outDir, "hooks.tsx")
		if err := os.WriteFile(hooksPath, []byte(out.HooksTSX), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", hooksPath, err)
		}
		fmt.Printf("wrote %s\n", hooksPath)
	}

	if *writeSchema {
		schemaBytes, err := json.MarshalIndent(schema, "", "  ")
		if err != nil {
			return err
		}
		schemaPath := filepath.Join(*outDir, "schema.json")
		if err := os.WriteFile(schemaPath, schemaBytes, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", schemaPath, err)
		}
		fmt.Printf("wrote %s\n", schemaPath)
	}

	fmt.Printf("generated SDK for %s (%d structs, %d functions, %d events)\n",
		schema.PkgPath, len(schema.Structs), len(schema.Functions), len(schema.Events))
	return nil
}

func runInspect(args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	rpcURL := fs.String("rpc", envOr("CASK_RPC", rpc.DefaultOnyxRPC), "RPC endpoint URL")
	gnowebURL := fs.String("gnoweb", envOr("CASK_GNOWEB", rpc.DefaultOnyxGnoweb), "gnoweb fallback URL")
	localDir := fs.String("local", "", "read .gno files from local directory")
	asJSON := fs.Bool("json", false, "output raw JSON schema")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cask inspect [flags] <realm_path>")
	}
	pkgPath := fs.Arg(0)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	files, err := loadSourceFiles(ctx, pkgPath, *localDir, *rpcURL, *gnowebURL)
	if err != nil {
		return err
	}

	schema, err := parser.ParseFiles(pkgPath, files)
	if err != nil {
		return err
	}

	if *asJSON {
		b, err := json.MarshalIndent(schema, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	}

	fmt.Printf("Realm:   %s (package %s)\n", schema.PkgPath, schema.PackageName)
	fmt.Printf("Structs: %d | Functions: %d | Events: %d\n\n", len(schema.Structs), len(schema.Functions), len(schema.Events))
	for _, fn := range schema.Functions {
		var pStr []string
		for _, p := range fn.Params {
			pStr = append(pStr, p.Name+" "+p.GnoType)
		}
		var rStr []string
		for _, r := range fn.Returns {
			rStr = append(rStr, r.GnoType)
		}
		fmt.Printf("  [%-6s] %s(%s)", fn.Kind, fn.Name, strings.Join(pStr, ", "))
		if len(rStr) > 0 {
			fmt.Printf(" -> (%s)", strings.Join(rStr, ", "))
		}
		fmt.Println()
	}
	if len(schema.Events) > 0 {
		fmt.Println("\nEvents:")
		for _, ev := range schema.Events {
			var fStr []string
			for _, f := range ev.Fields {
				fStr = append(fStr, f.Name+":"+f.GnoType)
			}
			fmt.Printf("  %s [%s] (%s)\n", ev.Name, ev.Source, strings.Join(fStr, ", "))
		}
	}
	return nil
}

func runEval(args []string) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	rpcURL := fs.String("rpc", envOr("CASK_RPC", rpc.DefaultOnyxRPC), "RPC endpoint URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return fmt.Errorf("usage: cask eval [--rpc url] <realm_path> <expr>")
	}
	pkgPath := fs.Arg(0)
	expr := fs.Arg(1)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client := rpc.NewClient(*rpcURL, "")
	vals, err := client.QueryEvalJSON(ctx, pkgPath, expr)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(vals, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

func runRender(args []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	rpcURL := fs.String("rpc", envOr("CASK_RPC", rpc.DefaultOnyxRPC), "RPC endpoint URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cask render [--rpc url] <realm_path> [subpath]")
	}
	pkgPath := fs.Arg(0)
	subPath := ""
	if fs.NArg() >= 2 {
		subPath = fs.Arg(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client := rpc.NewClient(*rpcURL, "")
	out, err := client.QueryRender(ctx, pkgPath, subPath)
	if err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", ":8090", "HTTP listen address")
	rpcURL := fs.String("rpc", envOr("CASK_RPC", rpc.DefaultOnyxRPC), "RPC endpoint URL")
	gnowebURL := fs.String("gnoweb", envOr("CASK_GNOWEB", rpc.DefaultOnyxGnoweb), "gnoweb source fallback URL")
	indexerURL := fs.String("indexer", envOr("CASK_INDEXER", rpc.DefaultOnyxIndexer), "transaction indexer GraphQL endpoint URL")
	webDir := fs.String("web", "web/dist", "playground static files directory (build the web app first)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return server.ListenAndServe(*addr, *rpcURL, *gnowebURL, *indexerURL, *webDir)
}

func loadSourceFiles(ctx context.Context, pkgPath, localDir, rpcURL, gnowebURL string) (map[string]string, error) {
	if localDir != "" {
		entries, err := os.ReadDir(localDir)
		if err != nil {
			return nil, fmt.Errorf("read local dir %s: %w", localDir, err)
		}
		files := make(map[string]string)
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".gno") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(localDir, e.Name()))
			if err != nil {
				return nil, err
			}
			files[e.Name()] = string(b)
		}
		return files, nil
	}
	client := rpc.NewClient(rpcURL, gnowebURL)
	return client.FetchPackageFiles(ctx, pkgPath)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func printUsage() {
	fmt.Println("cask - Typed SDK Generator & Live Event Engine for Gno.land")
	fmt.Println()
	fmt.Println("Usage:")
	fmt.Println("  cask <command> [flags]")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  gen <realm_path>              Generate typed TypeScript SDK & React hooks")
	fmt.Println("  inspect <realm_path>          Inspect parsed structs, functions, and events")
	fmt.Println("  eval <realm_path> <expr>      Evaluate a read-only expression via vm/qeval_json")
	fmt.Println("  render <realm_path> [path]    Fetch Render(path) Markdown via vm/qrender")
	fmt.Println("  serve [--addr :8090] [--indexer URL] Run the REST/SSE API and web playground")
	fmt.Println("  version                       Print cask version")
}
