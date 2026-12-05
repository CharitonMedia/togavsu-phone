package phone

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

type softphoneDescriptor struct {
	EmbedURL      string            `json:"embed_url"`
	AllowedOrigin string            `json:"allowed_origin"`
	Messages      map[string]string `json:"messages"`
}

func (s *Server) softphone(ctx context.Context) (softphoneDescriptor, error) {
	var d softphoneDescriptor
	err := s.callContract(ctx, contractPhone, "softphone", map[string]any{}, &d)
	if err != nil {
		return d, err
	}
	u, e := url.Parse(d.EmbedURL)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.Scheme+"://"+u.Host != d.AllowedOrigin {
		return d, unprocessable("Provider softphone origin does not match its embed")
	}
	return d, nil
}
func (s *Server) apiSoftphone(w http.ResponseWriter, r *http.Request, v viewer) {
	d, err := s.softphone(r.Context())
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}
func unsupported(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Code == "unsupported"
}
