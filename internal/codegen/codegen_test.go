package codegen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cask/internal/parser"
)

func TestGenerateDirectorySDKAndHooks(t *testing.T) {
	dirPath := filepath.Join("..", "..", "gno", "r", "cask", "directory", "directory.gno")
	src, err := os.ReadFile(dirPath)
	if err != nil {
		t.Fatalf("read directory.gno: %v", err)
	}

	schema, err := parser.ParseFiles("gno.land/r/cask/directory", map[string]string{
		"directory.gno": string(src),
	})
	if err != nil {
		t.Fatalf("ParseFiles error: %v", err)
	}

	out := Generate(schema, Options{GenerateHooks: true})

	requiredClient := []string{
		"export interface RealmEntry {",
		"UpdatedAtHeight: string;",
		"export interface RealmRegisteredEvent {",
		"export type DirectoryEvent =",
		"export class DirectoryClient {",
		`static readonly PKG_PATH = "gno.land/r/cask/directory";`,
		"async render(path = \"\"): Promise<string>",
		"async list(offset: number, limit: number): Promise<RealmEntry[]>",
		"async register(pkgPath: string, name: string, category: string, version: string, repoURL: string, eventsJSON: string, opts?: CallOptions): Promise<TxReceipt>",
	}
	for _, needle := range requiredClient {
		if !strings.Contains(out.ClientTS, needle) {
			t.Errorf("client.ts missing %q\n--- got ---\n%s", needle, out.ClientTS)
		}
	}

	requiredHooks := []string{
		"export function useDirectoryRender(",
		"export function useDirectoryList(",
		"export function useWriteDirectoryRegister(",
		"export function useDirectoryEvents(",
	}
	for _, needle := range requiredHooks {
		if !strings.Contains(out.HooksTSX, needle) {
			t.Errorf("hooks.tsx missing %q\n--- got ---\n%s", needle, out.HooksTSX)
		}
	}
}
