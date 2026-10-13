package repository

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/go-redis/redismock/v9"
	"github.com/stretchr/testify/suite"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
)

const testTTL = 3600

type nextRepoTest struct {
	saveCalls int
	getCalls  int
	saveErr   error
	getErr    error
	url       model.URLModel
}

func (r *nextRepoTest) Save(ctx context.Context, u model.URLModel) error {
	r.saveCalls++
	return r.saveErr
}

func (r *nextRepoTest) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	r.getCalls++
	if r.getErr != nil {
		return model.URLModel{}, r.getErr
	}
	return r.url, nil
}

type URLRedisSuite struct {
	suite.Suite
	nextRepo *nextRepoTest
	repo     *RedisURLRepo
	now      time.Time
	mock     redismock.ClientMock
}

func TestURLRedisSuite(t *testing.T) {
	suite.Run(t, new(URLRedisSuite))
}

func (s *URLRedisSuite) getMockModel() model.URLModel {
	return model.URLModel{
		Code:      "ABCDEF",
		LongURL:   "https://snapp.ir",
		CreatedAt: s.now,
	}
}

func (s *URLRedisSuite) SetupTest() {
	client, mock := redismock.NewClientMock()
	s.mock = mock
	s.now = time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	s.nextRepo = &nextRepoTest{url: s.getMockModel()}
	s.repo = NewRedisURLRepo(s.nextRepo, client, config.CacheConfig{
		Enabled: true,
		TTL:     testTTL,
	}, nil)
}

func (s *URLRedisSuite) TearDownTest() {
	s.NoError(s.mock.ExpectationsWereMet())
}

func (s *URLRedisSuite) marshal(u model.URLModel) []byte {
	raw, err := json.Marshal(u)
	s.Require().NoError(err)
	return raw
}

func (s *URLRedisSuite) TestKeyedCode() {
	s.Equal(cacheKeyPrefix, keyed(""))
	s.Equal("url:ABCDEF", keyed("ABCDEF"))
}

func (s *URLRedisSuite) TestGetByCodeGetsCached() {
	// Wanted go model
	want := s.getMockModel()
	// Wanted model marshaled as json
	raw := s.marshal(want)

	// Tells mock redis if code asks for `ABCDEF` return `string(raw)`
	s.mock.ExpectGet(keyed("ABCDEF")).SetVal(string(raw))
	// Tells mock redis if code set `raw` with key `ABCDEF`, return ok
	s.mock.ExpectSet(keyed("ABCDEF"), raw, testTTL*time.Second).SetVal("OK")

	// Gets the model from redis repo by `ABCDEF`
	got, err := s.repo.GetByCode(context.Background(), "ABCDEF")
	// We expect no error should be returned from getting model from redis repo
	s.Require().NoError(err)
	// Returned model and mock model should be identical
	s.Equal(want, got)
	// In order to getting model from repo, no nextRepo should be called, means model should be received from cache
	s.Zero(s.nextRepo.getCalls)
	// `ExpectationsWereMet` returns error if any expectation we set before is not met
	s.Error(s.mock.ExpectationsWereMet())
	// Wipes all expectations
	s.mock.ClearExpect()
}

func (s *URLRedisSuite) TestGetByCodeCacheNotExists() {
	// Wanted model
	want := s.getMockModel()
	// json marshalled model
	raw := s.marshal(want)
	// Tells redis mock when we ask for `ABCDEF` return nil
	s.mock.ExpectGet(keyed("ABCDEF")).RedisNil()
	// Tells redis mock if we set model with `ABCDEF` key return ok
	s.mock.ExpectSet(keyed("ABCDEF"), raw, testTTL*time.Second).SetVal("OK")

	// We try to get model from redis repo with key `ABCDEF`
	got, err := s.repo.GetByCode(context.Background(), "ABCDEF")
	// There should be no error returned
	s.Require().NoError(err)
	// Received model must be equal to mock model
	s.Equal(want, got)
	// Whole point of test, if redis returns nil model must be received from next repo, therefore nextRepo's getCalls must be increased
	s.Equal(1, s.nextRepo.getCalls)
}

func (s *URLRedisSuite) TestGetByCodeRedisErr() {
	want := s.getMockModel()
	raw := s.marshal(want)
	// Tells redis mock if we try to get `ABCDEF` key, return error
	s.mock.ExpectGet(keyed("ABCDEF")).SetErr(errors.New("connection error"))
	s.mock.ExpectSet(keyed("ABCDEF"), raw, testTTL*time.Second).SetVal("OK")

	// Same as above
	got, err := s.repo.GetByCode(context.Background(), "ABCDEF")
	s.Require().NoError(err)
	s.Equal(want, got)
	s.Equal(1, s.nextRepo.getCalls)
}

func (s *URLRedisSuite) TestGetByCodeBadEntry() {
	want := s.getMockModel()
	raw := s.marshal(want)
	s.mock.ExpectGet(keyed("ABCDEF")).SetVal("corrupt")
	s.mock.ExpectSet(keyed("ABCDEF"), raw, testTTL*time.Second).SetVal("OK")

	got, err := s.repo.GetByCode(context.Background(), "ABCDEF")
	s.Require().NoError(err)
	s.Equal(want, got)
	s.Equal(1, s.nextRepo.getCalls)
}

func (s *URLRedisSuite) TestGetByCodeNotFound() {
	want := s.getMockModel()
	raw := s.marshal(want)
	s.nextRepo.getErr = ErrNotFound
	s.mock.ExpectGet(keyed("ABCDEF")).RedisNil()
	s.mock.ExpectSet(keyed("ABCDEF"), raw, testTTL*time.Second).SetVal("OK")

	_, err := s.repo.GetByCode(context.Background(), "ABCDEF")
	s.Require().ErrorIs(err, ErrNotFound)
	s.Equal(1, s.nextRepo.getCalls)
	s.Error(s.mock.ExpectationsWereMet())
	s.mock.ClearExpect()
}

func (s *URLRedisSuite) TestSaveSetCache() {
	want := s.getMockModel()
	raw := s.marshal(want)
	s.mock.ExpectSet(keyed("ABCDEF"), raw, testTTL*time.Second).SetVal("OK")
	err := s.repo.Save(context.Background(), want)
	s.Require().NoError(err)
	s.Equal(1, s.nextRepo.saveCalls)
}

func (s *URLRedisSuite) TestSaveSetCacheFailsRepoSuccess() {
	want := s.getMockModel()
	raw := s.marshal(want)
	s.mock.ExpectSet(keyed("ABCDEF"), raw, testTTL*time.Second).SetErr(errors.New("cache write error"))

	err := s.repo.Save(context.Background(), want)
	s.Require().NoError(err)
	s.Equal(1, s.nextRepo.saveCalls)
}

func (s *URLRedisSuite) TestSaveRepoFailsSkipsCache() {
	want := s.getMockModel()
	raw := s.marshal(want)
	// Next repo rejects the row
	s.nextRepo.saveErr = ErrExists
	// Registered so ExpectationsWereMet can prove it never fired
	s.mock.ExpectSet(keyed("ABCDEF"), raw, testTTL*time.Second).SetVal("OK")

	err := s.repo.Save(context.Background(), want)
	s.Require().ErrorIs(err, ErrExists)
	s.Equal(1, s.nextRepo.saveCalls)
	// A row the durable repo rejected must not be cached, or the shortener
	// serves a URL that does not exist until the TTL expires
	s.Error(s.mock.ExpectationsWereMet())
	s.mock.ClearExpect()
}

func (s *URLRedisSuite) TestSaveMarshalFailsRepoSuccess() {
	// Year 10000 has no RFC 3339 form, so time.Time.MarshalJSON errors and
	// json.Marshal errors with it. Only way to reach the marshal branch in set().
	bad := model.URLModel{
		Code:      "ABCDEF",
		LongURL:   "https://snapp.ir",
		CreatedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	// Matches any SET, since the payload cannot be computed here. Registered so
	// ExpectationsWereMet can prove set() bailed before issuing the command.
	s.mock.CustomMatch(func(expected, actual []any) error { return nil }).
		ExpectSet(keyed("ABCDEF"), []byte(nil), testTTL*time.Second).SetVal("OK")

	err := s.repo.Save(context.Background(), bad)
	s.Require().NoError(err)
	s.Equal(1, s.nextRepo.saveCalls)
	// The row is committed, so a cache it cannot serialize must not fail Save
	s.Error(s.mock.ExpectationsWereMet())
	s.mock.ClearExpect()
}
