package db

import "time"

// OAuthClient is an MCP client that registered itself.
type OAuthClient struct {
	ID           string   `gorm:"primaryKey"`
	SecretHash   *string  // nil for public clients
	Name         string   `gorm:"not null"`
	RedirectURIs []string `gorm:"serializer:json;not null"`
	AuthMethod   string   `gorm:"not null"`
	CreatedAt    time.Time
	LastUsedAt   time.Time `gorm:"index;not null"`
}

// TableName names the table.
func (OAuthClient) TableName() string { return "oauth_clients" }

// OAuthCode is a one-time authorization code, stored only as a hash.
type OAuthCode struct {
	Hash          string    `gorm:"primaryKey"`
	ClientID      string    `gorm:"not null"`
	UserID        string    `gorm:"index;not null;type:uuid"`
	RedirectURI   string    `gorm:"not null"`
	CodeChallenge string    `gorm:"not null"`
	ExpiresAt     time.Time `gorm:"index;not null"`
}

// TableName names the table.
func (OAuthCode) TableName() string { return "oauth_codes" }

// OAuthGrant is one app a user approved. Its tokens work only while it exists.
type OAuthGrant struct {
	ID        string    `gorm:"primaryKey"`
	ClientID  string    `gorm:"not null"`
	UserID    string    `gorm:"index;not null;type:uuid"`
	ExpiresAt time.Time `gorm:"index;not null"`
	CreatedAt time.Time
}

// TableName names the table.
func (OAuthGrant) TableName() string { return "oauth_grants" }

// OAuthToken is an access or refresh token, stored only as a hash.
type OAuthToken struct {
	Hash      string     `gorm:"primaryKey"`
	Kind      string     `gorm:"not null"`
	GrantID   string     `gorm:"index;not null"`
	ExpiresAt time.Time  `gorm:"index;not null"`
	RotatedAt *time.Time // set once a refresh token has been replaced
	// SuccessorKey and the token itself derive its replacement, so a retry gets the same one.
	SuccessorKey string `gorm:"not null;default:''"`
}

// TableName names the table.
func (OAuthToken) TableName() string { return "oauth_tokens" }
