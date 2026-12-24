package cognito

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// NewProbe crea la función de alcanzabilidad de Cognito para /ready/idp. Hace
// GET al documento de descubrimiento OIDC público del user pool, igual que la
// sonda de Keycloak: no necesita permisos IAM (DEC-188 #5 solo da `Admin*`) ni
// gasta cuota de las operaciones de administración.
func NewProbe(cfg Config) (func(ctx context.Context) error, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	awsCfg, err := cargarAWS(cfg)
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("https://cognito-idp.%s.amazonaws.com/%s/.well-known/openid-configuration", awsCfg.Region, cfg.UserPoolID)
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{}
	}
	return func(ctx context.Context) error { return probe(ctx, url, client) }, nil
}

// probe devuelve un error saneado (sin URL ni pool) si el documento no responde 200.
func probe(ctx context.Context, url string, client *http.Client) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("idp:cognito no alcanzable")
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("idp:cognito no alcanzable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("idp:cognito respondió %d", resp.StatusCode)
	}
	return nil
}
