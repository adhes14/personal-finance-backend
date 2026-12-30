package auth

import (
	"context"
	"fmt"
	"log/slog"
	"net/smtp"
)

// Mailer abstracts transactional emails for password recovery and access provisioning.
type Mailer interface {
	SendPasswordReset(ctx context.Context, toEmail, resetURL, rawToken string) error
	SendTemporaryPassword(ctx context.Context, toEmail, fullName, tempPassword, loginURL string, isReset bool) error
	IsSMTPConfigured() bool
}

// ConsoleMailer logs transactional email metadata for local development when SMTP is not configured.
type ConsoleMailer struct{}

func (ConsoleMailer) SendPasswordReset(_ context.Context, toEmail, resetURL, _ string) error {
	slog.Info("password reset email (ConsoleMailer)", "to", toEmail, "reset_url", resetURL)
	return nil
}

func (ConsoleMailer) SendTemporaryPassword(_ context.Context, toEmail, fullName, _ string, loginURL string, isReset bool) error {
	// Never log the plaintext temporary password even in ConsoleMailer.
	slog.Info("temporary password email skipped (ConsoleMailer)", "to", toEmail, "full_name", fullName, "login_url", loginURL, "is_reset", isReset)
	return nil
}

func (ConsoleMailer) IsSMTPConfigured() bool {
	return false
}

// SMTPMailer sends transactional emails via standard SMTP.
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

func (m *SMTPMailer) IsSMTPConfigured() bool {
	return m.host != ""
}

func (m *SMTPMailer) SendPasswordReset(_ context.Context, toEmail, resetURL, _ string) error {
	subject := "Reset your Personal Finance password"
	body := fmt.Sprintf("You requested a password reset.\r\n\r\nOpen the link below to set a new password (valid for 15 minutes):\r\n%s\r\n\r\nIf you did not request this, you can safely ignore this email.\r\n", resetURL)
	return m.sendMail(toEmail, subject, body)
}

func (m *SMTPMailer) SendTemporaryPassword(_ context.Context, toEmail, fullName, tempPassword, loginURL string, isReset bool) error {
	greeting := "Hello,"
	if fullName != "" {
		greeting = fmt.Sprintf("Hello %s,", fullName)
	}

	subject := "Your Personal Finance access is ready"
	intro := "An administrator has approved your access and created your account."
	if isReset {
		subject = "Your Personal Finance password has been reset"
		intro = "An administrator has reset your password."
	}

	body := fmt.Sprintf(
		"%s\r\n\r\n%s\r\n\r\nEmail: %s\r\nTemporary password: %s\r\n\r\nSign in here:\r\n%s\r\n\r\nFor your security, you will be required to change this temporary password on your first sign in.\r\n",
		greeting, intro, toEmail, tempPassword, loginURL,
	)
	return m.sendMail(toEmail, subject, body)
}

func (m *SMTPMailer) sendMail(toEmail, subject, body string) error {
	addr := m.host + ":" + m.port
	headers := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n", m.from, toEmail, subject)
	msg := []byte(headers + "\r\n" + body)

	var auth smtp.Auth
	if m.user != "" || m.pass != "" {
		auth = smtp.PlainAuth("", m.user, m.pass, m.host)
	}
	if err := smtp.SendMail(addr, auth, m.from, []string{toEmail}, msg); err != nil {
		return fmt.Errorf("send smtp email: %w", err)
	}
	return nil
}
