package config

// collectValidationErrors is every problem of cfg's values. The strict load
// fails with them and the lenient one warns about them, so both keep one rule
// set.
func collectValidationErrors(cfg *Config) []error {
	var errs []error

	errs = append(errs, validateDrives(cfg)...)
	errs = append(errs, validateTransfers(&cfg.TransfersConfig)...)
	errs = append(errs, validateSafety(&cfg.SafetyConfig)...)
	errs = append(errs, validateSync(&cfg.SyncConfig)...)
	errs = append(errs, validateLogging(&cfg.LoggingConfig)...)

	return errs
}
