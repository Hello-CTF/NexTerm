// Package querycache builds GORM Gen query templates that long-lived services
// cache and share across concurrent calls.
package querycache

import (
	"context"
	"reflect"
	"sync"

	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"gorm.io/gorm"
)

const templateModelGuardName = "nexterm:fresh_template_model"

// templateModels holds the Statement.Model pointer of every table DAO in a
// cached query template built by NewQuery.
var templateModels sync.Map

// New builds a GORM Gen query template meant to be cached by a long-lived
// service and shared by concurrent calls (bind it to a transaction with store.QueryOn).
// Every DAO in it shares one Statement.Model pointer per table, and gorm writes
// map update values (and auto-update timestamps) into Statement.Model, so the
// template's models are registered and each statement gets a fresh one instead.
func New(db *gorm.DB) *query.Query {
	registerTemplateModelGuard(db)
	q := query.Use(db)
	value := reflect.ValueOf(q).Elem()
	for i := 0; i < value.NumField(); i++ {
		field := value.Field(i)
		if !field.CanAddr() || !field.Addr().CanInterface() {
			continue
		}
		if model := templateModel(field.Addr()); model != nil {
			templateModels.Store(model, struct{}{})
		}
	}
	return q
}

// templateModel returns the Statement.Model of one table DAO of a template.
// The generated table types keep their DO unexported, so it is reached through
// WithContext, whose session shares the template's Model pointer.
func templateModel(table reflect.Value) any {
	withContext := table.MethodByName("WithContext")
	if !withContext.IsValid() {
		return nil
	}
	out := withContext.Call([]reflect.Value{reflect.ValueOf(context.Background())})
	if len(out) != 1 || !out[0].CanInterface() {
		return nil
	}
	dao, ok := out[0].Interface().(interface{ UnderlyingDB() *gorm.DB })
	if !ok {
		return nil
	}
	model := dao.UnderlyingDB().Statement.Model
	if model == nil || reflect.TypeOf(model).Kind() != reflect.Pointer {
		return nil
	}
	return model
}

func registerTemplateModelGuard(db *gorm.DB) {
	callbacks := db.Callback()
	if callbacks.Update().Get(templateModelGuardName) != nil {
		return
	}
	_ = callbacks.Create().Before("*").Register(templateModelGuardName, freshTemplateModel)
	_ = callbacks.Query().Before("*").Register(templateModelGuardName, freshTemplateModel)
	_ = callbacks.Update().Before("*").Register(templateModelGuardName, freshTemplateModel)
	_ = callbacks.Delete().Before("*").Register(templateModelGuardName, freshTemplateModel)
	_ = callbacks.Row().Before("*").Register(templateModelGuardName, freshTemplateModel)
	_ = callbacks.Raw().Before("*").Register(templateModelGuardName, freshTemplateModel)
}

// freshTemplateModel swaps a shared template model on this statement for a new
// zero value of the same type, so nothing the statement assigns reaches the template.
func freshTemplateModel(db *gorm.DB) {
	model := db.Statement.Model
	if model == nil || reflect.TypeOf(model).Kind() != reflect.Pointer {
		return
	}
	if _, shared := templateModels.Load(model); !shared {
		return
	}
	fresh := reflect.New(reflect.TypeOf(model).Elem()).Interface()
	db.Statement.Model = fresh
	if db.Statement.Dest == model {
		db.Statement.Dest = fresh
		db.Statement.ReflectValue = reflect.Indirect(reflect.ValueOf(fresh))
	}
}
