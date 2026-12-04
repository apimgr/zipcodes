package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/graphql"
	"github.com/apimgr/zipcodes/src/server"
	"github.com/apimgr/zipcodes/src/swagger"
)

func main() {
	promote := flag.Bool("promote", false, "promote reviewed generated API snapshots into the source tree")
	flag.Parse()
	if flag.NArg() != 0 {
		fail(errors.New("unexpected generator arguments"))
	}
	if err := generate(*promote || os.Getenv("OPENAPI_PROMOTE") == "1"); err != nil {
		fail(err)
	}
}

func generate(promote bool) error {
	workingDirectory, err := os.Getwd()
	if err != nil {
		return err
	}
	root, err := projectRoot(workingDirectory)
	if err != nil {
		return err
	}
	temporaryRoot, err := projectTempDir(root)
	if err != nil {
		return err
	}
	runsDirectory := filepath.Join(temporaryRoot, "runs")
	if err := os.MkdirAll(runsDirectory, 0o755); err != nil {
		return fmt.Errorf("create project run directory: %w", err)
	}
	runDirectory, err := os.MkdirTemp(runsDirectory, "generated-api-")
	if err != nil {
		return fmt.Errorf("create generated API run directory: %w", err)
	}
	candidateDirectory := filepath.Join(runDirectory, "generated-api")
	if err := os.Mkdir(candidateDirectory, 0o755); err != nil {
		_ = os.RemoveAll(runDirectory)
		return fmt.Errorf("create generated API candidate directory: %w", err)
	}
	keepCandidate := false
	defer func() {
		if !keepCandidate {
			_ = os.RemoveAll(runDirectory)
		}
	}()

	openAPI, err := generateOpenAPI()
	if err != nil {
		return err
	}
	graphQL, err := graphql.SchemaSDL()
	if err != nil {
		return fmt.Errorf("generate GraphQL schema: %w", err)
	}
	candidates := []struct {
		name     string
		snapshot string
		contents []byte
	}{
		{name: "openapi.json", snapshot: filepath.Join(root, "src", "swagger", "openapi.json"), contents: openAPI},
		{name: "schema.graphql", snapshot: filepath.Join(root, "src", "graphql", "schema.graphql"), contents: []byte(strings.TrimRight(graphQL, "\n") + "\n")},
	}
	candidatePaths := make([]string, len(candidates))
	for index, candidate := range candidates {
		candidatePath := filepath.Join(candidateDirectory, candidate.name)
		if err := os.WriteFile(candidatePath, candidate.contents, 0o644); err != nil {
			return fmt.Errorf("write %s candidate: %w", candidate.name, err)
		}
		candidatePaths[index] = candidatePath
	}
	for index, candidate := range candidates {
		candidatePath := candidatePaths[index]
		if err := checkOrPromote(candidate.snapshot, candidatePath, promote); err != nil {
			keepCandidate = true
			return fmt.Errorf("%s snapshot: %w; candidate at %s", candidate.name, err, candidatePath)
		}
	}
	if promote {
		fmt.Println("Promoted reviewed API snapshots.")
	} else {
		fmt.Println("OpenAPI and GraphQL snapshots match generated candidates.")
	}
	return nil
}

func checkOrPromote(snapshotPath, candidatePath string, promote bool) error {
	candidate, err := os.ReadFile(candidatePath)
	if err != nil {
		return fmt.Errorf("read candidate: %w", err)
	}
	if promote {
		if err := os.WriteFile(snapshotPath, candidate, 0o644); err != nil {
			return fmt.Errorf("promote reviewed candidate: %w", err)
		}
		return nil
	}
	snapshot, err := os.ReadFile(snapshotPath)
	if err != nil {
		return fmt.Errorf("read committed snapshot: %w", err)
	}
	if !bytes.Equal(candidate, snapshot) {
		return fmt.Errorf("drift detected; review the candidate and explicitly promote it")
	}
	return nil
}

func generateOpenAPI() ([]byte, error) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		return nil, err
	}
	cfg := config.DefaultConfig()
	instance := server.New(db, cfg, "127.0.0.1", "8080", "generated", "", "", nil)
	request := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/v1/server/swagger", nil)
	specification, buildErr := swagger.BuildOpenAPISpec(request, "/api/v1", instance.APIRoutes(), server.BuildURL, false)
	closeErr := db.Close()
	if buildErr != nil {
		return nil, buildErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	contents, err := json.MarshalIndent(specification, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(contents, '\n'), nil
}

func projectRoot(start string) (string, error) {
	current := start
	for {
		if _, err := os.Stat(filepath.Join(current, "go.mod")); err == nil {
			return current, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", errors.New("could not find project go.mod")
		}
		current = parent
	}
}

func projectTempDir(root string) (string, error) {
	if value := os.Getenv("PROJECT_TMP_DIR"); value != "" {
		return filepath.Abs(value)
	}
	variables, err := readProjectVariables(filepath.Join(root, "IDEA.md"))
	if err != nil {
		return "", err
	}
	org := firstNonempty(os.Getenv("PROJECT_ORG"), variables["project_org"])
	name := firstNonempty(os.Getenv("INTERNAL_NAME"), variables["internal_name"], variables["project_name"])
	if org == "" || name == "" {
		return "", errors.New("project_org and internal_name must be defined in IDEA.md")
	}
	temporaryRoot := os.Getenv("TMPDIR")
	if temporaryRoot == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve project temporary root: %w", err)
		}
		temporaryRoot = filepath.Join(home, ".local", "tmp")
	}
	return filepath.Join(temporaryRoot, org, name), nil
}

func readProjectVariables(path string) (map[string]string, error) {
	values := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read project identity file: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, found := strings.Cut(line, ":")
		if found {
			switch strings.TrimSpace(key) {
			case "project_org", "internal_name", "project_name":
				values[strings.TrimSpace(key)] = strings.TrimSpace(value)
			}
		}
	}
	return values, nil
}

func firstNonempty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
