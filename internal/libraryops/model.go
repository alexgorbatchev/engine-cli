// Package libraryops plans library and media changes against known collections.
package libraryops

import "github.com/alexgorbatchev/engine-cli/internal/undocoverage"

type Options struct {
	Path        string `json:"path"`
	Destination string `json:"destination"`
	Mode        string `json:"mode"`
	SharedMode  string `json:"shared_mode"`
	DeleteMedia bool   `json:"delete_media"`
	KeepShared  bool   `json:"keep_shared"`
	DryRun      bool   `json:"dry_run"`
	PlanToken   string `json:"plan_token"`
	ConfirmPath string `json:"confirm_path"`
	Action      string `json:"-"`
}

type Library struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

type File struct {
	Path        string    `json:"path"`
	Destination string    `json:"destination,omitempty"`
	Action      string    `json:"action"`
	Size        int64     `json:"size"`
	Title       string    `json:"title,omitempty"`
	Artist      string    `json:"artist,omitempty"`
	Libraries   []Library `json:"libraries"`
	Missing     bool      `json:"missing"`
	Hash        string    `json:"hash"`
	IDs         []int64   `json:"-"`
	// present is true when an aggregate destination already holds the same media.
	present bool
	// stored is the path as the collection stores it.
	stored string
}

type Plan struct {
	Action               string                `json:"action"`
	Path                 string                `json:"path"`
	Destination          string                `json:"destination,omitempty"`
	Applicable           bool                  `json:"applicable"`
	RequiredBytes        int64                 `json:"required_bytes"`
	DestinationFreeBytes *uint64               `json:"destination_free_bytes,omitempty"`
	Files                []File                `json:"files"`
	AffectedLibraries    []Library             `json:"affected_libraries"`
	UnavailableLibraries []Library             `json:"unavailable_libraries"`
	Warnings             []string              `json:"warnings"`
	PlanToken            string                `json:"plan_token"`
	UndoCoverage         undocoverage.Coverage `json:"undo_coverage"`
	databases            map[string]string
}
