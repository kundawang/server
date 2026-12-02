package database

import (
	"database/sql"
	"time"

	"github.com/gotify/server/v3/fracdex"
	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetApplicationByToken returns the application for the given token or nil.
func (d *GormDatabase) GetApplicationByToken(token string) (*model.Application, error) {
	app := new(model.Application)
	err := d.DB.Where("token = ?", token).Find(app).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if app.Token == token {
		return app, err
	}
	return nil, err
}

// GetApplicationByID returns the application for the given id or nil.
func (d *GormDatabase) GetApplicationByID(id uint) (*model.Application, error) {
	app := new(model.Application)
	err := d.DB.Where("id = ?", id).Find(app).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if app.ID == id {
		return app, err
	}
	return nil, err
}

// CreateApplication creates an application.
func (d *GormDatabase) CreateApplication(application *model.Application) error {
	return d.DB.Transaction(func(tx *gorm.DB) error {
		if application.SortKey == "" {
			sortKey := ""
			err := tx.Model(&model.Application{}).Select("sort_key").Where("user_id = ?", application.UserID).Order("sort_key DESC").Limit(1).Find(&sortKey).Error
			if err != nil && err != gorm.ErrRecordNotFound {
				return err
			}
			application.SortKey, err = fracdex.KeyBetween(sortKey, "")
			if err != nil {
				return err
			}
		}

		return tx.Create(application).Error
	}, &sql.TxOptions{Isolation: sql.LevelSerializable})
}

// DeleteApplicationByID deletes an application by its id.
func (d *GormDatabase) DeleteApplicationByID(id uint) error {
	d.DeleteMessagesByApplication(id)
	d.DeleteApplicationMembersByApplication(id)
	return d.DB.Where("id = ?", id).Delete(&model.Application{}).Error
}

// GetApplicationsByUser returns all applications from a user.
func (d *GormDatabase) GetApplicationsByUser(userID uint) ([]*model.Application, error) {
	var apps []*model.Application
	err := d.DB.Where("user_id = ?", userID).Order("sort_key, id ASC").Find(&apps).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return apps, err
}

// GetApplicationsByUserIncludingMemberships returns all applications owned by
// the user or shared with the user through an application membership. Shared
// applications are marked via the non-persisted Shared field.
func (d *GormDatabase) GetApplicationsByUserIncludingMemberships(userID uint) ([]*model.Application, error) {
	var apps []*model.Application
	err := d.DB.
		Where("applications.user_id = ?", userID).
		Or("applications.id IN (?)",
			d.DB.Model(&model.ApplicationMember{}).Select("application_id").Where("user_id = ?", userID),
		).
		Order("applications.sort_key, applications.id ASC").
		Find(&apps).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if err != nil {
		return apps, err
	}
	sharedIDs, err := d.GetSharedApplicationIDsForUser(userID)
	if err != nil {
		return nil, err
	}
	shared := make(map[uint]struct{}, len(sharedIDs))
	for _, id := range sharedIDs {
		shared[id] = struct{}{}
	}
	for _, app := range apps {
		if _, ok := shared[app.ID]; ok {
			app.Shared = true
		}
	}
	return apps, nil
}

// UpdateApplication updates an application.
func (d *GormDatabase) UpdateApplication(app *model.Application) error {
	return d.updateExisting(app)
}

// UpdateApplicationTokenLastUsed updates the last used time of the application token.
func (d *GormDatabase) UpdateApplicationTokenLastUsed(token string, t *time.Time) error {
	return d.DB.Model(&model.Application{}).Where("token = ?", token).Update("last_used", t).Error
}

// IsApplicationMember returns whether the given user is a member of the given application.
func (d *GormDatabase) IsApplicationMember(applicationID, userID uint) (bool, error) {
	var count int64
	err := d.DB.Model(&model.ApplicationMember{}).
		Where("application_id = ? AND user_id = ?", applicationID, userID).
		Count(&count).Error
	return count > 0, err
}
