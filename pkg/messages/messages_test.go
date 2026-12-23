package messages

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

// repositoryEventsFixture holds encoded repository events that the TypeScript
// package's tests decode, so that they read what Gelato's encoder writes.
const repositoryEventsFixture = "../../packages/gelato-messages/testdata/repository-events.json"

func TestRepositoryEventsFixtureMatchesEncoder(t *testing.T) {
	events := map[string]RepositoryEvent{
		// The encoder writes a time with a fraction of a second and one
		// without in different forms.
		"allFields": {
			ID:          "8c5f3f0e-6a4e-4c56-9d53-0f6f6a1f7b11",
			Type:        EventRepositoryRemotePushed,
			Repository:  "platform/api",
			ProjectName: "Platform API",
			Remote:      "origin",
			Mirror:      true,
			OldName:     "platform/old-api",
			NewName:     "platform/api",
			Ref:         "refs/heads/main",
			Branch:      "main",
			Tag:         "v1.0.0",
			OldSHA:      "0000000000000000000000000000000000000000",
			NewSHA:      "4b825dc642cb6eb9a060e54bf8d69288fbee4904",
			Actor:       "ada",
			Timestamp:   time.Date(2026, 12, 1, 12, 34, 56, 789123456, time.UTC),
		},
		"requiredFields": {
			ID:         "2f1c1d1a-3b52-4b0e-8a35-5f0f3f0c9a22",
			Type:       EventRepositoryAdded,
			Repository: "docs",
			Timestamp:  time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		},
	}

	encoded := make(map[string]string, len(events))
	for name, event := range events {
		data, err := Marshal(event)
		if err != nil {
			t.Fatalf("Marshal(%s): %v", name, err)
		}
		encoded[name] = hex.EncodeToString(data)
	}
	want, err := json.MarshalIndent(encoded, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')

	got, err := os.ReadFile(repositoryEventsFixture)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s differs from what Marshal writes. Replace its content with:\n%s", repositoryEventsFixture, want)
	}
}

func TestEventSubjectsPreserveRepositoryNesting(t *testing.T) {
	got := EventSubjects("gelato", EventRepositoryAdded, "platform/api")
	want := []string{
		"gelato.events.repo.platform.api.repository.added",
		"gelato.events.type.repository.added.platform.api",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("EventSubjects() = %#v, want %#v", got, want)
	}
}

func TestRepoSubjectTokensEncodeUnsafeCharactersPerPathSegment(t *testing.T) {
	got := RepoSubjectTokens("/platform/api.v2/my repo/")
	want := []string{"platform", "api%2Ev2", "my%20repo"}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RepoSubjectTokens() = %#v, want %#v", got, want)
	}
}
