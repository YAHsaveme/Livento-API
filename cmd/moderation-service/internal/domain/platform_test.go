package domain

import "testing"

func TestIsValidPlatform(t *testing.T) {
	t.Parallel()

	tests := []struct {
		platform string
		want     bool
	}{
		{PlatformTikTok, true},
		{PlatformFacebook, true},
		{PlatformYouTube, true},
		{PlatformInstagram, true},
		{PlatformTwitch, true},
		{PlatformShopee, true},
		{PlatformLazada, true},
		{PlatformZalo, true},
		{PlatformX, true},
		{PlatformLinkedIn, true},
		{PlatformKick, true},
		{PlatformAPI, true},
		{PlatformSimulator, true},
		{PlatformCustom, true},
		{"", false},
		{"unknown", false},
		{"TikTok", false},
	}

	for _, test := range tests {
		test := test
		t.Run(test.platform, func(t *testing.T) {
			t.Parallel()
			if got := IsValidPlatform(test.platform); got != test.want {
				t.Fatalf("IsValidPlatform(%q) = %t, want %t", test.platform, got, test.want)
			}
		})
	}
}
