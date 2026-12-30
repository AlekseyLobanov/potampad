package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/spf13/cobra"
)

const readinessTimeout = 2 * time.Second

var (
	errHealthAddress = errors.New("healthcheck address must be loopback")
	errHealthTimeout = errors.New("healthcheck timeout must be greater than zero and at most two seconds")
	errHealthStatus  = errors.New("readiness endpoint did not return HTTP 200")
)

func healthcheckCommand() *cobra.Command {
	var address string
	var timeout time.Duration
	command := &cobra.Command{Use: "healthcheck", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		if timeout <= 0 || timeout > readinessTimeout {
			return errHealthTimeout
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return fmt.Errorf("parse healthcheck address: %w", err)
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return errHealthAddress
		}
		client := &http.Client{Timeout: timeout, Transport: &http.Transport{}, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
		defer client.CloseIdleConnections()
		request, err := http.NewRequestWithContext(c.Context(), http.MethodGet, "http://"+address+"/readyz", nil)
		if err != nil {
			return fmt.Errorf("create readiness request: %w", err)
		}
		response, err := client.Do(request)
		if err != nil {
			return fmt.Errorf("request readiness: %w", err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("%w: %d", errHealthStatus, response.StatusCode)
		}
		return nil
	}}
	command.Flags().StringVar(&address, "address", "127.0.0.1:8080", "Local server address")
	command.Flags().DurationVar(&timeout, "timeout", readinessTimeout, "HTTP readiness timeout")
	return command
}
