package repository

import "gorm.io/gorm"

type URLPostgresRepo struct {
	db *gorm.DB
}
