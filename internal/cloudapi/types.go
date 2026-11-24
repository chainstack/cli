package cloudapi

// Organization is the fields of the API key's organization
// (GET /v2/organization) that chainstack shows.
type Organization struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
