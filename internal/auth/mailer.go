package auth

import (
	"context"
	"fmt"
	"log/slog"
	"net/smtp"
)

// Mailer abstracts transactional emails for password recovery.
type Mailer interface {
	SendPasswordReset(ctx context.Context, toEmail, resetURL, rawToken string) error
}

// ConsoleMailer logs password reset links for local development when SMTP is not configured.
type ConsoleMailer struct{}

func (ConsoleMailer) SendPasswordReset(_ context.Context, toEmail, resetURL, _ string) error {
	slog.Info("password reset email (ConsoleMailer)", "to", toEmail, "reset_url", resetURL)
	return nil
}

// SMTPMailer sends password reset emails via standard SMTP.
type SMTPMailer struct {
	host string
	port string
	user string
	pass string
	from string
}

func NewSMTPMailer(host, port, user, pass, from string) *SMTPMailer {
	return &SMTPMailer{
		host: host,
		port: port,
		user: user,
		pass: pass,
		from: from,
	}
}

func (m *SMTPMailer) SendPasswordReset(_ context.Context, toEmail, resetURL, _ string) error {
	addr := m.host + ":" + m.port
	subject := "Subject: Reset your Personal Finance password\r\n"
	headers := fmt.Sprintf("From: %s\r\nTo: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n", m.from, toEmail)
	body := fmt.Sprintf("You requested a password reset.\r\n\r\nOpen the link below to set a new password (valid for 15 minutes):\r\n%s\r\n\r\nIf you did not request this, you can safely ignore this email.\r\n", resetURL)
	msg := []byte(headers + subject + "\r\n" + body)

	var auth smtp.Auth
	if m.user != "" || m.pass != "" {
		auth = smtp.PlainAuth("", m.user, m.pass, m.host)
	}
	if err := smtp.SendMail(addr, auth, m.from, []string{toEmail}, msg); err != nil {
		return fmt.Errorf("send smtp email: %w", err)
	}
	return nil
}
