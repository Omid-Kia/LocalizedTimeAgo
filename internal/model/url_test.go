package model

import (
	"testing"

	"github.com/stretchr/testify/suite"
	"gorm.io/gorm/schema"
)

type URLModelSuite struct {
	suite.Suite
}

func TestURLModelSuite(t *testing.T) {
	suite.Run(t, new(URLModelSuite))
}

func (s *URLModelSuite) TestModelTableName() {
	s.Require().Equal("urls", URLModel{}.TableName())
}

func (s *URLModelSuite) TestValueAndPointerBothImplementTabler() {
	var value any = URLModel{}
	var pointer any = &URLModel{}

	v, ok := value.(schema.Tabler)
	s.Require().True(ok, "URLModel value must implement schema.Tabler")
	s.Require().Equal("urls", v.TableName())

	p, ok := pointer.(schema.Tabler)
	s.Require().True(ok, "*URLModel must implement schema.Tabler")
	s.Require().Equal("urls", p.TableName())
}
