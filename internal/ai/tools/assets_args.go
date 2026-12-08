package tools

// ListAssetsArgs filters list_assets; every field is optional.
type ListAssetsArgs struct {
	Query string   `json:"query,omitempty" jsonschema_description:"Case-insensitive substring matched against the asset name, host and username"`
	Tags  []string `json:"tags,omitempty" jsonschema_description:"Only assets carrying all of these tags (case-insensitive exact match)"`
	Kind  string   `json:"kind,omitempty" jsonschema_description:"Only assets of this kind, for example ssh or local"`
	Limit int      `json:"limit,omitempty" jsonschema_description:"Maximum assets returned (1-500; default 100)"`
}

type AssetGetArgs struct {
	AssetID string `json:"asset_id" jsonschema:"required" jsonschema_description:"Asset id from list_assets"`
}

type AssetCreateArgs struct {
	Kind          string    `json:"kind" jsonschema:"required,enum=ssh,enum=telnet,enum=winrm,enum=rdp,enum=vnc" jsonschema_description:"Asset kind"`
	Name          string    `json:"name" jsonschema:"required" jsonschema_description:"Display name"`
	Host          *string   `json:"host,omitempty" jsonschema_description:"Host name or address"`
	Port          *int      `json:"port,omitempty" jsonschema_description:"Port (1-65535)"`
	Username      *string   `json:"username,omitempty" jsonschema_description:"Login user name"`
	Tags          *[]string `json:"tags,omitempty" jsonschema_description:"Tags, without commas"`
	TerminalMode  *string   `json:"terminal_mode,omitempty" jsonschema:"enum=auto,enum=durable,enum=regular" jsonschema_description:"Terminal mode: auto, durable (持久终端) or regular (临时终端)"`
	Encoding      *string   `json:"encoding,omitempty" jsonschema_description:"Character encoding name, for example utf-8"`
	CredentialRef *string   `json:"credential_ref,omitempty" jsonschema_description:"Id of an existing vault credential to use for login; secrets and passwords are never accepted here"`
}

type AssetUpdateArgs struct {
	AssetID         string    `json:"asset_id" jsonschema:"required" jsonschema_description:"Asset id from list_assets"`
	ExpectedVersion int64     `json:"expected_version" jsonschema:"required" jsonschema_description:"The version value returned by asset_get; the update fails when the asset changed since"`
	Name            *string   `json:"name,omitempty" jsonschema_description:"New display name"`
	Host            *string   `json:"host,omitempty" jsonschema_description:"New host name or address"`
	Port            *int      `json:"port,omitempty" jsonschema_description:"New port (1-65535)"`
	Username        *string   `json:"username,omitempty" jsonschema_description:"New login user name"`
	Tags            *[]string `json:"tags,omitempty" jsonschema_description:"Replace the tags with this list (an empty list clears them)"`
	TerminalMode    *string   `json:"terminal_mode,omitempty" jsonschema:"enum=auto,enum=durable,enum=regular" jsonschema_description:"Terminal mode: auto, durable (持久终端) or regular (临时终端)"`
	Encoding        *string   `json:"encoding,omitempty" jsonschema_description:"Character encoding name, for example utf-8"`
	CredentialRef   *string   `json:"credential_ref,omitempty" jsonschema_description:"Id of an existing vault credential to use for login; secrets and passwords are never accepted here"`
	ClearCredential bool      `json:"clear_credential,omitempty" jsonschema_description:"Remove the credential reference; cannot be combined with credential_ref"`
}

func (a AssetCreateArgs) fields() AssetFields {
	kind, name := a.Kind, a.Name
	return AssetFields{Kind: &kind, Name: &name, Host: a.Host, Port: a.Port, Username: a.Username, Tags: a.Tags,
		TerminalMode: a.TerminalMode, Encoding: a.Encoding, CredentialRef: a.CredentialRef}
}

func (a AssetUpdateArgs) fields() AssetFields {
	return AssetFields{Name: a.Name, Host: a.Host, Port: a.Port, Username: a.Username, Tags: a.Tags,
		TerminalMode: a.TerminalMode, Encoding: a.Encoding, CredentialRef: a.CredentialRef, ClearCredential: a.ClearCredential}
}
