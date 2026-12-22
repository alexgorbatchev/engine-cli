package main

import (
	"os"
	"path/filepath"

	"github.com/alexgorbatchev/engine-cli/internal/api"
	"github.com/spf13/cobra"
)

const browseMusicFlag = "browse-music-folder"
const browseVolumeFlag = "approve-browse-volume"

type apiBrowseFlags struct {
	music   []string
	volumes []string
}

func (f *apiBrowseFlags) register(command *cobra.Command) {
	command.Flags().StringArrayVar(&f.music, browseMusicFlag, nil, "Allow Import & export to browse this music folder; repeat for multiple folders")
	command.Flags().StringArrayVar(&f.volumes, browseVolumeFlag, nil, "Approve browsing this mounted removable volume; repeat for multiple drives")
}

func (f *apiBrowseFlags) apply(command *cobra.Command, config *api.Config) {
	config.BrowseMusicFolders = f.music
	if !command.Flags().Changed(browseMusicFlag) {
		config.BrowseMusicFolders = filepath.SplitList(os.Getenv("ENGINE_BROWSE_MUSIC_FOLDERS"))
	}
	config.BrowseRemovableVolumes = f.volumes
	if !command.Flags().Changed(browseVolumeFlag) {
		config.BrowseRemovableVolumes = filepath.SplitList(os.Getenv("ENGINE_APPROVED_BROWSE_VOLUMES"))
	}
}
