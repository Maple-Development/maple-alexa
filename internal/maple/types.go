package maple

type Track struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	Duration float64 `json:"duration"`
}

type Source struct {
	Type   string `json:"type"`
	ID     string `json:"id,omitempty"`
	Label  string `json:"label,omitempty"`
	Edited bool   `json:"edited,omitempty"`
}

type Playing struct {
	Track
	Artwork string `json:"artwork,omitempty"`
}

type Collection struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Subtitle string `json:"subtitle"`
	Count    int    `json:"count"`
}

type ArtworkRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type Query struct {
	Type   string       `json:"type"`
	Kind   string       `json:"kind"`
	ID     string       `json:"id"`
	Offset int          `json:"offset"`
	Limit  int          `json:"limit"`
	Items  []ArtworkRef `json:"items"`
}

type State struct {
	Track    *Playing `json:"track"`
	Playing  bool     `json:"playing"`
	Position float64  `json:"position"`
	Duration float64  `json:"duration"`
	Shuffle  bool     `json:"shuffle"`
	Loop     string   `json:"loop"`
	Volume   int      `json:"volume"`
	Source   Source   `json:"source"`
	Queue    []Track  `json:"queue"`
}

type Snapshot struct {
	Before   []Track `json:"before"`
	Current  Track   `json:"current"`
	Queue    []Track `json:"queue"`
	Position float64 `json:"position"`
	Playing  bool    `json:"playing"`
	Shuffle  bool    `json:"shuffle"`
	Loop     string  `json:"loop"`
	Source   Source  `json:"source"`
}

type Command struct {
	Type     string    `json:"type"`
	Position float64   `json:"position"`
	Volume   float64   `json:"volume"`
	Enabled  bool      `json:"enabled"`
	Mode     string    `json:"mode"`
	Index    int       `json:"index"`
	Snapshot *Snapshot `json:"snapshot"`
	Tracks   []Track   `json:"tracks"`
	Next     bool      `json:"next"`
	Kind     string    `json:"kind"`
	ID       string    `json:"id"`
	TrackID  string    `json:"trackId"`
}

type QueueResult struct {
	Matched bool `json:"matched"`
	Missing int  `json:"missing"`
}

type Reply struct {
	OK         bool         `json:"ok"`
	Error      string       `json:"error,omitempty"`
	Result     *QueueResult `json:"result,omitempty"`
	ID         string       `json:"id,omitempty"`
	TransferID string       `json:"transferId,omitempty"`
}

type Capabilities struct {
	Control  bool     `json:"control"`
	Receive  bool     `json:"receive"`
	Library  bool     `json:"library"`
	Commands []string `json:"commands"`
}

type Registration struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Host         string       `json:"host,omitempty"`
	TrackCount   int          `json:"trackCount"`
	Capabilities Capabilities `json:"capabilities"`
	Protocol     int          `json:"protocol"`
}

type AudioFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type"`
}

type Offer struct {
	ID    string    `json:"id"`
	File  AudioFile `json:"file"`
	Batch *struct {
		ID    string `json:"id"`
		Index int    `json:"index"`
		Count int    `json:"count"`
	} `json:"batch"`
}

type Ended struct {
	TransferID string `json:"transferId"`
	Reason     string `json:"reason"`
}

type PlaybackStart struct {
	PlaybackID   string   `json:"playbackId"`
	Title        string   `json:"title"`
	Artist       string   `json:"artist"`
	Album        string   `json:"album"`
	Duration     *float64 `json:"duration"`
	Playing      bool     `json:"playing"`
	Position     float64  `json:"position"`
	PlaybackRate float64  `json:"playbackRate"`
	Resume       bool     `json:"resume,omitempty"`
}

type PlaybackUpdate struct {
	PlaybackID   string   `json:"playbackId"`
	Playing      bool     `json:"playing"`
	Position     float64  `json:"position"`
	PlaybackRate float64  `json:"playbackRate"`
	Duration     *float64 `json:"duration"`
}

type PlaybackStop struct {
	PlaybackID string `json:"playbackId"`
}

type PlaybackOwnership struct {
	PlaybackID string `json:"playbackId"`
}
