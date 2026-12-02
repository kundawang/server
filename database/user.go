package database

import (
	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetUserByName returns the user by the given name or nil.
func (d *GormDatabase) GetUserByName(name string) (*model.User, error) {
	user := new(model.User)
	err := d.DB.Where("name = ?", name).Find(user).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if user.Name == name {
		return user, err
	}
	return nil, err
}

// GetUserByOIDC returns the user bound to the given oidc id or nil.
func (d *GormDatabase) GetUserByOIDC(oidcID string) (*model.User, error) {
	user := new(model.User)
	err := d.DB.Where("oidc_id = ?", oidcID).Find(user).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if user.OIDCID != nil && *user.OIDCID == oidcID {
		return user, err
	}
	return nil, err
}

// GetUserByID returns the user by the given id or nil.
func (d *GormDatabase) GetUserByID(id uint) (*model.User, error) {
	user := new(model.User)
	err := d.DB.Find(user, id).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if user.ID == id {
		return user, err
	}
	return nil, err
}

// CountUser returns the user count which satisfies the given condition.
func (d *GormDatabase) CountUser(condition ...any) (int64, error) {
	c := int64(-1)
	handle := d.DB.Model(new(model.User))
	if len(condition) == 1 {
		handle = handle.Where(condition[0])
	} else if len(condition) > 1 {
		handle = handle.Where(condition[0], condition[1:]...)
	}
	err := handle.Count(&c).Error
	return c, err
}

// GetUsers returns all users.
func (d *GormDatabase) GetUsers() ([]*model.User, error) {
	var users []*model.User
	err := d.DB.Find(&users).Error
	return users, err
}

// DeleteUserByID deletes a user by its id.
func (d *GormDatabase) DeleteUserByID(id uint) error {
	apps, _ := d.GetApplicationsByUser(id)
	for _, app := range apps {
		d.DeleteApplicationByID(app.ID)
	}
	clients, _ := d.GetClientsByUser(id)
	for _, client := range clients {
		d.DeleteClientByID(client.ID)
	}
	pluginConfs, _ := d.GetPluginConfByUser(id)
	for _, conf := range pluginConfs {
		d.DeletePluginConfByID(conf.ID)
	}
	return d.DB.Where("id = ?", id).Delete(&model.User{}).Error
}

// UpdateUser updates a user.
func (d *GormDatabase) UpdateUser(user *model.User) error {
	return d.updateExisting(user)
}

// UpdateUserFields updates only the given columns of a user.
//
// Unlike UpdateUser this does not write stale values of all other columns back
// to the database, which prevents concurrent logins and management requests
// from overwriting each other (for example the admin permission or the OIDC
// identity binding).
func (d *GormDatabase) UpdateUserFields(user *model.User, fields ...string) error {
	return d.DB.Model(user).Select(fields).Updates(user).Error
}

// UpdateUserAdmin updates only the admin permission of a user.
func (d *GormDatabase) UpdateUserAdmin(id uint, admin bool) error {
	return d.DB.Model(&model.User{}).Where("id = ?", id).Update("admin", admin).Error
}

// UpdateUserAdminIfNotOIDC updates only the admin permission of a user, but
// only when the user is not linked to an OIDC identity. It reports whether a
// row was updated.
//
// This closes the race where a management request reads a user before an OIDC
// login links it to an identity: the conditional update then affects no rows
// and cannot overwrite the permission resolved by the identity provider.
func (d *GormDatabase) UpdateUserAdminIfNotOIDC(id uint, admin bool) (bool, error) {
	result := d.DB.Model(&model.User{}).Where("id = ? AND oidc_id IS NULL", id).Update("admin", admin)
	return result.RowsAffected > 0, result.Error
}

// CreateUser creates a user.
func (d *GormDatabase) CreateUser(user *model.User) error {
	return d.DB.Create(user).Error
}
