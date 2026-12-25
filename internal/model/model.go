package model

import "time"

type Account struct {
	ID               string
	Email            string
	Name             string
	PasswordHash     string
	Role             string
	Enabled          bool
	NotifyOnDownload bool
	CreatedAt        time.Time
	BrandLogoPath    string // path to logo file under data/branding/
	BrandColor       string // hex color for header/buttons
	BrandAccent      string // hex color for links/accents
	BrandName        string // display name on download pages
	BrandFooter      string // footer text on download pages
}

// BrandingData provides branding info for download page templates.
type BrandingData struct {
	LogoURL string // "/branding/{account_id}/logo" or empty
	Color   string // hex color
	Accent  string // hex color
	Name    string // org name
	Footer  string // footer text
	Message string // campaign-specific message
}

type Session struct {
	ID        string
	AccountID string
	CreatedAt time.Time
	ExpiresAt time.Time
}

type Asset struct {
	ID           string
	AccountID    string
	OriginalName string
	AssetType    string
	OriginalPath string
	FileSize     int64
	SHA256       string
	MimeType     string
	Duration     *float64
	Width        *int64
	Height       *int64
	PageCount    *int
	CreatedAt    time.Time
}

type Recipient struct {
	ID        string
	AccountID string
	Name      string
	Email     string
	Org       string
	CreatedAt time.Time
}

type Campaign struct {
	ID                   string
	AccountID            string
	AssetID              string
	Name                 string
	MaxDownloads         *int
	ExpiresAt            *time.Time
	VisibleWM            bool
	InvisibleWM          bool
	State                string
	CreatedAt            time.Time
	PublishedAt          *time.Time
	DownloadPasswordHash string     // bcrypt hash of download password (empty = no password)
	IPAllowlist          string     // JSON array of CIDR strings (empty = no restriction)
	AccessStart          *time.Time // access window start (nil = no start restriction)
	AccessEnd            *time.Time // access window end (nil = no end restriction)
	RequireEmailVerify   bool
	CampaignMessage      string // custom message shown to recipients
}

// The Has methods take a value, not a pointer: templates call them on the
// Campaign inside a CampaignSummary, which html/template cannot address.

// HasPasswordProtection returns true if this campaign requires a password to download.
func (c Campaign) HasPasswordProtection() bool {
	return c.DownloadPasswordHash != ""
}

// HasIPAllowlist returns true if this campaign restricts downloads by IP.
func (c Campaign) HasIPAllowlist() bool {
	return c.IPAllowlist != "" && c.IPAllowlist != "[]"
}

// HasAccessWindow returns true if this campaign has a time-window restriction.
func (c Campaign) HasAccessWindow() bool {
	return c.AccessStart != nil || c.AccessEnd != nil
}

type CampaignSummary struct {
	Campaign
	AssetName       string
	AssetType       string
	AssetCount      int
	RecipientCount  int
	DownloadedCount int
	JobsTotal       int
	JobsCompleted   int
	JobsFailed      int
	CreatorName     string
}

type DownloadToken struct {
	ID               string
	CampaignID       string
	RecipientID      string
	MaxDownloads     *int
	DownloadCount    int
	State            string
	WatermarkedPath  *string
	WatermarkPayload []byte
	SHA256Output     *string
	OutputSizeBytes  *int64
	ExpiresAt        *time.Time
	CreatedAt        time.Time
}

type TokenWithRecipient struct {
	DownloadToken
	RecipientName  string
	RecipientEmail string
	RecipientOrg   string
	LastDownloadAt *time.Time
	DownloadEvents []DownloadEvent
}

type DownloadEvent struct {
	ID          string
	TokenID     string
	CampaignID  string
	RecipientID string
	AssetID     string
	IPAddress   string
	UserAgent   string
	CreatedAt   time.Time
}

type CampaignAsset struct {
	ID         string
	CampaignID string
	AssetID    string
	SortOrder  int
	CreatedAt  time.Time
}

type Job struct {
	ID           string
	JobType      string
	CampaignID   string
	TokenID      string
	AssetID      string
	State        string
	Progress     int
	ErrorMessage string
	InputPath    string
	ResultData   string
	RetryCount   int
	MaxRetries   int
	CreatedAt    time.Time
	StartedAt    *time.Time
	CompletedAt  *time.Time
}

type APIKey struct {
	ID         string
	AccountID  string
	Name       string
	KeyPrefix  string
	KeyHash    string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

type Webhook struct {
	ID        string
	AccountID string
	URL       string
	Secret    string
	Events    string
	Enabled   bool
	CreatedAt time.Time
}

type WebhookDelivery struct {
	ID                  string
	WebhookID           string
	EventType           string
	EventID             string
	PayloadJSON         string
	AttemptNumber       int
	ResponseStatus      *int
	ResponseBodyPreview string
	ErrorMessage        string
	State               string
	NextRetryAt         *time.Time
	DeliveredAt         *time.Time
	CreatedAt           time.Time
}

type UploadSession struct {
	ID             string
	AccountID      string
	Filename       string
	Size           int64
	MimeType       string
	ChunkSize      int64
	TotalChunks    int
	ReceivedChunks []int
	Status         string
	StoragePath    string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	ExpiresAt      time.Time
}

type RecipientGroup struct {
	ID          string
	AccountID   string
	Name        string
	Description string
	CreatedAt   time.Time
}

type RecipientGroupSummary struct {
	RecipientGroup
	MemberCount int
}

type RecipientGroupMember struct {
	Recipient
	AddedAt time.Time
}

type GroupBadge struct {
	ID   string
	Name string
}

type RecipientWithGroups struct {
	Recipient
	Groups []GroupBadge
}

type DownloadOTP struct {
	ID        string
	TokenID   string
	CodeHash  string
	Email     string
	CreatedAt time.Time
	ExpiresAt time.Time
	UsedAt    *time.Time
}
