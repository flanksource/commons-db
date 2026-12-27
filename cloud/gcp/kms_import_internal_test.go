package gcp

import (
	"encoding/hex"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("wrapping a key as in the examples of RFC 5649", func(key, wrapped string) {
	kek, _ := hex.DecodeString("5840df6e29b02af1ab493b705bf16ea1ae8338f4dcc176a8")
	plain, _ := hex.DecodeString(key)
	got, err := wrapPadded(kek, plain)
	Expect(err).NotTo(HaveOccurred())
	Expect(hex.EncodeToString(got)).To(Equal(wrapped))
},
	Entry("20 bytes", "c37b7e6492584340bed12207808941155068f738", "138bdeaa9b8fa7fc61f97742e72248ee5ae6ae5360d1ae6a5f54f373fa543b6a"),
	Entry("7 bytes", "466f7250617369", "afbeb0f07dfbf5419200f2ccb50bb24f"),
)
