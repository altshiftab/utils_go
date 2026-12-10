package url_allower_config

type Config struct {
	AllowLocalhost           bool
	AllowedDomains           []string
	AllowedRegisteredDomains []string
	// AllowedDomainsAndSubdomains are domains a host is allowed as, and with every name under
	// them: "example.com" allows example.com and a.b.example.com, and not notexample.com.
	AllowedDomainsAndSubdomains []string
}
type Option func(*Config)

func New(options ...Option) *Config {
	config := &Config{}
	for _, option := range options {
		option(config)
	}

	return config
}

func WithAllowLocalhost(allowLocalhost bool) Option {
	return func(config *Config) {
		config.AllowLocalhost = allowLocalhost
	}
}

func WithAllowedDomains(allowedDomains []string) Option {
	return func(config *Config) {
		config.AllowedDomains = allowedDomains
	}
}

func WithAllowedRegisteredDomains(allowedRegisteredDomains []string) Option {
	return func(config *Config) {
		config.AllowedRegisteredDomains = allowedRegisteredDomains
	}
}

// WithAllowedDomainsAndSubdomains allows a host that is one of the domains or any name under one,
// beside whatever the other options allow. It suits a domain whose every name is the caller's own,
// where the hosts under it come and go and a list of them would have to follow.
func WithAllowedDomainsAndSubdomains(domains []string) Option {
	return func(config *Config) {
		config.AllowedDomainsAndSubdomains = domains
	}
}
