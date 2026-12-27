// SPDX-License-Identifier: Apache-2.0

package dump

import (
	"bytes"
	"compress/gzip"
	"errors"
	"slices"
	"strings"
	"testing"
)

const (
	postgres = "--\n-- PostgreSQL database dump\n--\n\n\\restrict x\n\n-- Dumped from database version 9.6.24\n-- Dumped by pg_dump version 17.6 (Debian 17.6-1)\n\n"
	mysql    = "-- MySQL dump 10.13  Distrib 8.0.36, for Linux (x86_64)\n--\n-- Host: localhost    Database: shop\n-- ------------------------------------------------------\n-- Server version\t8.0.36-0ubuntu0.22.04.1\n\n"
	data     = "-- Data for Name: orders; Type: TABLE DATA; Schema: public; Owner: shop\n--\n\n"
)

func header(version byte, compression []byte) string {
	b := append([]byte{'P', 'G', 'D', 'M', 'P', 1, version, 0, 4, 8, 1}, compression...)
	b = append(b, make([]byte, 7*5)...)
	for _, s := range []string{"shop", "16.4", "17.6 (Debian 17.6-1)"} {
		b = append(append(b, 0, byte(len(s)), 0, 0, 0), s...)
	}
	return string(b)
}

func TestInspect(t *testing.T) {
	var zipped bytes.Buffer
	z := gzip.NewWriter(&zipped)
	z.Write([]byte(postgres + data + "COPY public.orders (id) FROM stdin;\n1\n\\.\n"))
	z.Close()
	for name, tt := range map[string]struct {
		dump string
		want Dump
		err  error
	}{
		"COPY":               {postgres + data + "COPY public.empty (id) FROM stdin;\n\\.\n\n" + data + "COPY public.\"Order Lines\" (id) FROM stdin;\n1\n\\.\n", Dump{PostgreSQL, [2]int{17, 6}, "sql", `public."Order Lines"`}, nil},
		"INSERT":             {postgres + "-- Name: f(); Type: FUNCTION\nINSERT INTO public.audit VALUES (1);\n" + data + "INSERT INTO public.orders VALUES (1);\n", Dump{PostgreSQL, [2]int{17, 6}, "sql", "public.orders"}, nil},
		"compressed":         {zipped.String(), Dump{PostgreSQL, [2]int{17, 6}, "sql.gz", "public.orders"}, nil},
		"Windows lines":      {strings.ReplaceAll(postgres+data+"COPY public.orders (id) FROM stdin;\n1\n\\.\n", "\n", "\r\n"), Dump{PostgreSQL, [2]int{17, 6}, "sql", "public.orders"}, nil},
		"custom":             {header(14, []byte{1, 1, 0, 0, 0}), Dump{PostgreSQL, [2]int{17}, "custom", ""}, nil},
		"custom, newer":      {header(16, []byte{1}), Dump{PostgreSQL, [2]int{17}, "custom", ""}, nil},
		"custom, cut":        {header(16, []byte{1})[:60], Dump{}, ErrDamaged},
		"MySQL":              {mysql + "DELIMITER ;;\nINSERT INTO `audit` VALUES (1);;\nDELIMITER ;\nINSERT INTO `orders` VALUES (1),(2);\n", Dump{MySQL, [2]int{8, 0}, "sql", "`orders`"}, nil},
		"MySQL, long row":    {mysql + "/* " + strings.Repeat("x", 200<<10) + "INSERT INTO `a` */\nINSERT INTO `orders` VALUES ('" + strings.Repeat("x", 200<<10) + "');\n", Dump{MySQL, [2]int{8, 0}, "sql", "`orders`"}, nil},
		"MySQL, USE":         {mysql + "USE `my shop`;\nINSERT INTO `orders` VALUES (1);\n", Dump{MySQL, [2]int{8, 0}, "sql", "`my shop`.`orders`"}, nil},
		"MariaDB":            {strings.ReplaceAll(mysql, "8.0.36-0ubuntu0.22.04.1", "5.5.5-10.6.12-MariaDB") + "INSERT INTO `orders` VALUES (1);\n", Dump{MariaDB, [2]int{10, 6}, "sql", "`orders`"}, nil},
		"phpMyAdmin":         {"-- phpMyAdmin SQL Dump\n-- version 5.2.1\n--\n-- Host: 127.0.0.1\n-- Server version: 10.4.28-MariaDB\n\nINSERT INTO `orders` (`id`) VALUES\n(1);\n", Dump{MariaDB, [2]int{10, 4}, "sql", "`orders`"}, nil},
		"no rows":            {postgres + data + "COPY public.empty (id) FROM stdin;\n\\.\n", Dump{}, ErrNoRows},
		"damaged":            {zipped.String()[:zipped.Len()-40], Dump{}, ErrDamaged},
		"pg_dumpall":         {"--\n-- PostgreSQL database cluster dump\n--\n", Dump{}, ErrSeveral},
		"--create":           {postgres + "CREATE DATABASE shop WITH TEMPLATE = template0;\n", Dump{}, ErrSeveral},
		"--all-databases":    {strings.Replace(mysql, "Database: shop", "Database: ", 1), Dump{}, ErrSeveral},
		"dump in an archive": {"database.sql\x00\x00\x00\n" + postgres + data, Dump{}, ErrNoDump},
		"other text":         {"SELECT 1;\n", Dump{}, ErrNoDump},
		"empty":              {"", Dump{}, ErrNoDump},
	} {
		d, err := Inspect(strings.NewReader(tt.dump))
		if !errors.Is(err, tt.err) || err == nil && *d != tt.want {
			t.Errorf("%s: %+v, %v", name, d, err)
		}
	}
}

func TestRoles(t *testing.T) {
	got := Roles(strings.NewReader(`ALTER TABLE public.orders OWNER TO shop;
ALTER TABLE public.lines OWNER TO shop;
ALTER FUNCTION public.f() OWNER TO postgres;
GRANT SELECT ON TABLE public.orders TO "Read Only" WITH GRANT OPTION;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO pg_monitor;
ALTER DEFAULT PRIVILEGES FOR ROLE admin IN SCHEMA public GRANT SELECT ON TABLES TO viewer;
CREATE POLICY p ON public.orders FOR SELECT TO shop, tenant USING (true);
ALTER TABLE ONLY public.y ATTACH PARTITION public.y26 FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
1	GRANT x TO nobody;
`))
	if want := []string{`"shop"`, `"Read Only"`, `"admin"`, `"viewer"`, `"tenant"`}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func FuzzInspect(f *testing.F) {
	f.Add([]byte(postgres + data + "COPY public.orders (id) FROM stdin;\n1\n"))
	f.Add([]byte(mysql + "INSERT INTO `orders` VALUES (1);\n"))
	f.Add([]byte(header(14, []byte{1, 1, 0, 0, 0})))
	f.Fuzz(func(t *testing.T, b []byte) {
		if d, err := Inspect(bytes.NewReader(b)); err == nil && (d.System == "" || strings.Contains(d.Table, ";")) {
			t.Errorf("%+v", d)
		}
		Roles(bytes.NewReader(b))
	})
}
