package model

import "time"

type URLModel struct {
	Code      string    `gorm:"primaryKey;column:code"`
	LongURL   string    `gorm:"column:long_url;not null"`
	CreatedAt time.Time `gorm:"column:created_at;not null"`
}

func (URLModel) TableName() string {
	return "urls"
}
