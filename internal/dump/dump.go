// SPDX-License-Identifier: Apache-2.0

// Package dump reads what database dumps say about themselves.
package dump

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	PostgreSQL = "PostgreSQL"
	MySQL      = "MySQL"
	MariaDB    = "MariaDB"
)

// Dump is what is needed to restore a dump and to look at one of its tables.
type Dump struct {
	System  string
	Version [2]int // the oldest server that is sure to understand it
	Format  string // custom, sql or sql.gz
	Table   string // the first one with rows, quoted for SQL; empty if Format is custom
}

var (
	ErrNoDump  = errors.New("not a dump")
	ErrSeveral = errors.New("the dump holds several databases or creates its own; make one of a single database, without --create or --all-databases")
	ErrNoRows  = errors.New("the dump has no table with rows")
	ErrDamaged = errors.New("the dump cannot be read completely")
)

const (
	pgName = `(?:"(?:[^";]|"")+"|[a-z_][a-z0-9_$]*)`
	myName = "`(?:[^`;]|``)+`"

	headerLines = 100
)

var (
	pgVersion = regexp.MustCompile(`^-- Dumped by pg_dump version (\d+)(?:\.(\d+))?`)
	myVersion = regexp.MustCompile(`^-- Server version:?\s+(?:5\.5\.5-)?(\d+)\.(\d+)`)
	pgData    = regexp.MustCompile(`^(?:COPY|INSERT INTO) ((?:` + pgName + `\.)?` + pgName + `) `)
	myData    = regexp.MustCompile(`^(?:INSERT|REPLACE)(?: IGNORE)? INTO (` + myName + `)`)
	myUse     = regexp.MustCompile(`^USE (` + myName + `)`)
	pgGrantee = regexp.MustCompile(` (?:TO|FROM|FOR ROLE) (` + pgName + `(?:, ` + pgName + `)*)(?:[ ;]|$)`)
	pgRole    = regexp.MustCompile(pgName)
	digits    = regexp.MustCompile(`^\d+`)
)

// Inspect reads a dump up to the first row of a table.
func Inspect(r io.Reader) (*Dump, error) {
	b := bufio.NewReaderSize(r, 64<<10)
	if start, _ := b.Peek(5); string(start) == "PGDMP" {
		return custom(b)
	}
	format := "sql"
	if start, _ := b.Peek(2); string(start) == "\x1f\x8b" {
		z, err := gzip.NewReader(b)
		if err != nil {
			return nil, ErrNoDump
		}
		b, format = bufio.NewReaderSize(z, 64<<10), "sql.gz"
	}
	// An archive can contain a dump, but its own header has empty bytes.
	if start, _ := b.Peek(512); bytes.IndexByte(start, 0) >= 0 {
		return nil, ErrNoDump
	}
	d := &Dump{Format: format}
	next, stop := iter.Pull2(lines(b))
	defer stop()
	if err := d.header(next); err != nil {
		return nil, err
	}
	find := d.postgresTable
	if d.System != PostgreSQL {
		find = d.mysqlTable
	}
	return d, find(next)
}

type reading = func() (string, error, bool)

func (d *Dump) header(next reading) error {
	for range headerLines {
		line, err, ok := next()
		if !ok || err != nil {
			return ErrNoDump
		}
		if strings.HasPrefix(line, "-- PostgreSQL database cluster dump") || strings.HasPrefix(line, "-- Host: ") && strings.HasSuffix(strings.TrimSpace(line), "Database:") {
			return ErrSeveral
		}
		m := pgVersion.FindStringSubmatch(line)
		if m != nil {
			d.System = PostgreSQL
		} else if m = myVersion.FindStringSubmatch(line); m != nil {
			d.System = MySQL
			if strings.Contains(strings.ToLower(line), "mariadb") {
				d.System = MariaDB
			}
		}
		if m != nil {
			d.Version = [2]int{number(m[1]), number(m[2])}
			return nil
		}
	}
	return ErrNoDump
}

func number(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func (d *Dump) postgresTable(next reading) error {
	data := false
	for {
		line, err, ok := next()
		if !ok || err != nil {
			return ended(err)
		}
		switch {
		case strings.HasPrefix(line, "CREATE DATABASE "):
			return ErrSeveral
		case strings.HasPrefix(line, "-- Data for Name: "):
			data = true
		case strings.HasPrefix(line, "-- Name: "):
			data = false
		case data:
			m := pgData.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if strings.HasPrefix(line, "COPY ") {
				if row, err, ok := next(); !ok || err != nil {
					return ErrDamaged
				} else if row == `\.` {
					continue
				}
			}
			d.Table = m[1]
			return nil
		}
	}
}

func (d *Dump) mysqlTable(next reading) error {
	database, routine := "", false
	for {
		line, err, ok := next()
		if !ok || err != nil {
			return ended(err)
		}
		if strings.HasPrefix(line, "DELIMITER ") {
			routine = line != "DELIMITER ;"
		} else if m := myUse.FindStringSubmatch(line); m != nil {
			database = m[1] + "."
		} else if m := myData.FindStringSubmatch(line); m != nil && !routine {
			d.Table = database + m[1]
			return nil
		}
	}
}

func ended(err error) error {
	if err != nil {
		return ErrDamaged
	}
	return ErrNoRows
}

// custom reads the header of pg_dump --format=custom.
func custom(r *bufio.Reader) (*Dump, error) {
	head := make([]byte, 11) // PGDMP, version of the format, two sizes, kind
	if _, err := io.ReadFull(r, head); err != nil || head[8] == 0 || head[8] > 8 || head[10] != 1 {
		return nil, ErrNoDump
	}
	integer := func() (int, error) {
		b := make([]byte, 9)
		_, err := io.ReadFull(r, b[:1+head[8]])
		return int(binary.LittleEndian.Uint64(b[1:])), err
	}
	text := func() (string, error) {
		n, err := integer()
		if err != nil || n < 0 || n > 1<<10 {
			return "", ErrDamaged
		}
		b := make([]byte, n)
		_, err = io.ReadFull(r, b)
		return string(b), err
	}
	if head[5] == 1 && head[6] < 15 {
		integer() // compression level
	} else {
		r.ReadByte() // compression method
	}
	for range 7 {
		integer() // time of the dump
	}
	_, err1 := text() // database
	_, err2 := text() // server
	version, err3 := text()
	if errors.Join(err1, err2, err3) != nil {
		return nil, ErrDamaged
	}
	return &Dump{System: PostgreSQL, Version: [2]int{number(digits.FindString(version))}, Format: "custom"}, nil
}

// Roles returns the roles that an SQL dump of PostgreSQL expects, quoted for
// SQL. It can also name some that the dump only mentions.
func Roles(r io.Reader) []string {
	var found []string
	for line, err := range lines(bufio.NewReaderSize(r, 64<<10)) {
		if err != nil {
			break
		}
		if !strings.HasSuffix(line, ";") || !slices.ContainsFunc([]string{"ALTER ", "GRANT ", "REVOKE ", "CREATE POLICY "}, func(p string) bool { return strings.HasPrefix(line, p) }) {
			continue
		}
		for _, m := range pgGrantee.FindAllStringSubmatch(line, -1) {
			for _, role := range pgRole.FindAllString(m[1], -1) {
				if role[0] != '"' {
					role = `"` + role + `"`
				}
				if !slices.Contains([]string{`"postgres"`, `"public"`, `"none"`}, role) && !strings.HasPrefix(role, `"pg_`) && !slices.Contains(found, role) {
					found = append(found, role)
				}
			}
		}
	}
	return found
}

// lines returns the start of every line, because rows can be very long.
func lines(r *bufio.Reader) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		for {
			b, err := r.ReadSlice('\n')
			line := strings.TrimRight(string(b), "\r\n")
			for err == bufio.ErrBufferFull {
				_, err = r.ReadSlice('\n')
			}
			if err != nil && err != io.EOF {
				yield("", err)
				return
			}
			if (err == nil || line != "") && !yield(line, nil) || err != nil {
				return
			}
		}
	}
}
