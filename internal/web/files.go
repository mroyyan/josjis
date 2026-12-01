package web

import "io/fs"

func fsReadFile(s *Server, name string) ([]byte, error) { return fs.ReadFile(s.static, name) }
