package config

type Storage struct {
	Driver string `yaml:"driver"`
	DSN    string `yaml:"dsn"`
}
