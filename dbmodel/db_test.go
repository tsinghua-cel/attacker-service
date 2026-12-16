package dbmodel

import (
	"fmt"
	"github.com/astaxie/beego/orm"
	"os"
	"sync"
	"testing"
)

var initDB sync.Once

func requireDB(t *testing.T) {
	dsn := os.Getenv("TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires TEST_MYSQL_DSN for an isolated test database")
	}
	initDB.Do(func() { DbInit(dsn, "") })
}

func TestAttestReward(t *testing.T) {
	requireDB(t)
	reward := &AttestReward{
		Epoch:          1,
		ValidatorIndex: 1,
		HeadAmount:     1,
		TargetAmount:   1,
		SourceAmount:   1,
	}
	err := NewAttestRewardRepository(orm.NewOrm()).Create(reward)
	if err != nil {
		t.Fatal(err)
	}
	if GetMaxAttestRewardEpoch(nil) != 1 {
		fmt.Println("max epoch is ", GetMaxAttestRewardEpoch(nil))
		t.Fatal("max epoch error")
	}
	if list := GetRewardListByEpoch(1); len(list) != 1 {
		t.Fatal("get reward list by epoch error")
	}
}

func TestGetRewardListByValidatorIndex(t *testing.T) {
	requireDB(t)
	list := GetRewardListByValidatorIndex(0)
	t.Log(list)
}
