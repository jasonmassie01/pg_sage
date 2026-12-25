package store

// PreviewCreate validates the same input and key requirements as Create.
// The caller may check both credentials before publishing a registration.
func (s *DatabaseStore) PreviewCreate(in DatabaseInput) (string, string, error) {
	if err := s.checkCreate(in); err != nil {
		return "", "", err
	}
	observation := databaseConnectionString(in.Host, in.Port, in.DatabaseName,
		in.Username, in.Password, in.SSLMode)
	action := ""
	if in.Action != nil && in.Action.Username != "" {
		action = databaseConnectionString(in.Host, in.Port, in.DatabaseName,
			in.Action.Username, in.Action.Password, in.SSLMode)
	}
	return observation, action, nil
}
