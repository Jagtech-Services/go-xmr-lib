package httpclient

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestWithoutRedirectsCopies(t *testing.T) {
	jar := http.CookieJar(nil)
	orig := &http.Client{Timeout: 7 * time.Second, Jar: jar}
	cp := WithoutRedirects(orig)
	if cp == orig {
		t.Fatal("WithoutRedirects returned the caller's client")
	}
	if orig.CheckRedirect != nil {
		t.Fatal("WithoutRedirects changed the caller's client")
	}
	if cp.Timeout != orig.Timeout || cp.Transport != orig.Transport {
		t.Fatalf("copy lost settings: %+v", cp)
	}
	if err := cp.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}
	if nilCopy := WithoutRedirects(nil); nilCopy.CheckRedirect == nil || nilCopy.Timeout != 0 {
		t.Fatalf("WithoutRedirects(nil) = %+v", nilCopy)
	}
}
