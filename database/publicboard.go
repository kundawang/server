package database

import (
	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetPublicBoardByToken returns the public board with the given capability
// token or nil when no board uses it (unknown, rotated away or revoked).
func (d *GormDatabase) GetPublicBoardByToken(token string) (*model.PublicBoard, error) {
	board := new(model.PublicBoard)
	err := d.DB.Where("token = ?", token).Find(board).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if board.Token == token {
		return board, err
	}
	return nil, err
}

// GetPublicBoardByApplicationID returns the public board of the application
// or nil when the application has not published a board.
func (d *GormDatabase) GetPublicBoardByApplicationID(applicationID uint) (*model.PublicBoard, error) {
	board := new(model.PublicBoard)
	err := d.DB.Where("application_id = ?", applicationID).Find(board).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if board.ApplicationID == applicationID {
		return board, err
	}
	return nil, err
}

// CreatePublicBoard persists a newly published public board.
func (d *GormDatabase) CreatePublicBoard(board *model.PublicBoard) error {
	return d.DB.Create(board).Error
}

// UpdatePublicBoardToken rotates the capability token of an existing board.
func (d *GormDatabase) UpdatePublicBoardToken(applicationID uint, token string) error {
	return d.DB.Model(&model.PublicBoard{}).
		Where("application_id = ?", applicationID).
		Update("token", token).Error
}

// DeletePublicBoardByApplicationID revokes the public board of an application.
// After this call every old board link and stream token is unresolved.
func (d *GormDatabase) DeletePublicBoardByApplicationID(applicationID uint) error {
	return d.DB.Where("application_id = ?", applicationID).Delete(&model.PublicBoard{}).Error
}
