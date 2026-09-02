package model

type URLModel struct {
	Code    string `gorm:"code"`
	LongURL string `gorm:"long_url"`
}
