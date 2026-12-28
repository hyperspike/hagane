package server

// SetMavenSnapshotBuilds sets how many builds of a SNAPSHOT are kept.
func (s *Server) SetMavenSnapshotBuilds(n int) { s.pkg.snapshotBuilds = n }
