package ops

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
)

type mailTransport func(*http.Request) (*http.Response, error)

func (f mailTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestResendDelivery(t *testing.T) {
	c := config.Default().Mail
	c.Recipients = []string{"a@example.net", "b@example.net"}
	c.Resend = config.ResendConfig{APIKey: "test-key", From: "wx@example.org"}
	for status, want := range map[int]error{200: nil, 400: errRejected, 307: errUncertain, 503: errUncertain} {
		calls := 0
		err := sendResend(t.Context(), c, "title", "message", mailTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Method != "POST" || r.URL.String() != "https://api.resend.com/emails" || r.Header.Get("Authorization") != "Bearer test-key" {
				t.Fatal("unexpected request")
			}
			var body struct {
				From, Subject, HTML string
				To                  []string
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.To) != 2 || body.From != c.Resend.From || body.HTML != "message" || body.Subject != "title" {
				t.Fatal(body)
			}
			return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://other.example.org/"}}, Body: io.NopCloser(strings.NewReader("private response"))}, nil
		}))
		if err != want || calls != 1 {
			t.Fatal(status, err, calls)
		}
	}
}

// Speak SMTP over loopback using the Go test certificate, without contacting a provider.
func TestSMTPDelivery(t *testing.T) {
	cert := httptest.NewTLSServer(http.NotFoundHandler())
	defer cert.Close()
	roots := x509.NewCertPool()
	roots.AddCert(cert.Certificate())
	for _, mode := range []string{"tls", "starttls"} {
		t.Run(mode, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			c := config.Default().Mail
			c.Recipients = []string{"one@example.org", "two@example.org"}
			c.SMTP = config.SMTPConfig{Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, Encryption: mode, Username: "test", Password: "secret", From: "wx@example.org"}
			result := make(chan error, 1)
			go func() { result <- serveSMTP(l, cert.TLS, mode) }()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err = sendSMTP(ctx, c, "微信离线", []byte("html"), &tls.Config{ServerName: c.SMTP.Host, RootCAs: roots})
			if serverErr := <-result; serverErr != nil || err != nil {
				t.Fatal(serverErr, err)
			}
		})
	}
}

func serveSMTP(l net.Listener, secure *tls.Config, mode string) error {
	conn, err := l.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if mode == "tls" {
		conn = tls.Server(conn, secure)
	}
	reader := bufio.NewReader(conn)
	fmt.Fprint(conn, "220 test ready\r\n")
	expect := func(prefix, reply string) error {
		line, err := reader.ReadString('\n')
		if err != nil || !strings.HasPrefix(line, prefix) {
			return fmt.Errorf("expected %s: %v", prefix, err)
		}
		_, err = fmt.Fprint(conn, reply+"\r\n")
		return err
	}
	if mode == "starttls" {
		if err := expect("EHLO ", "250-test\r\n250 STARTTLS"); err != nil {
			return err
		}
		if err := expect("STARTTLS", "220 ready"); err != nil {
			return err
		}
		conn = tls.Server(conn, secure)
		reader = bufio.NewReader(conn)
	}
	for _, pair := range [][2]string{
		{"EHLO ", "250-test\r\n250 AUTH PLAIN"},
		{"AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00test\x00secret")), "235 ok"},
		{"MAIL FROM:<wx@example.org>", "250 ok"},
		{"RCPT TO:<one@example.org>", "250 ok"},
		{"RCPT TO:<two@example.org>", "250 ok"},
		{"DATA", "354 send"},
	} {
		if err := expect(pair[0], pair[1]); err != nil {
			return err
		}
	}
	var data strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return err
		}
		if line == ".\r\n" {
			break
		}
		data.WriteString(line)
	}
	if !strings.Contains(data.String(), "Subject: =?") || !strings.HasSuffix(data.String(), "\r\n\r\naHRtbA==\r\n") {
		return fmt.Errorf("invalid MIME message")
	}
	fmt.Fprint(conn, "250 accepted\r\n")
	return expect("QUIT", "221 bye")
}
