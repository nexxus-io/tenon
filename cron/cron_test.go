package cron

import (
	"context"
	"testing"
	"time"
)

func TestJobSpecValidate(t *testing.T) {
	validRun := func(context.Context) error { return nil }

	cases := []struct {
		name    string
		spec    JobSpec
		wantErr bool
	}{
		{
			name: "valid spec",
			spec: JobSpec{
				Name:          "cleanup",
				Schedule:      "0 */5 * * *",
				Timeout:       time.Minute,
				OverlapPolicy: OverlapSkipIfRunning,
				Run:           validRun,
			},
		},
		{
			name:    "missing name",
			spec:    JobSpec{Schedule: "* * * * *", Run: validRun},
			wantErr: true,
		},
		{
			name:    "missing schedule",
			spec:    JobSpec{Name: "cleanup", Run: validRun},
			wantErr: true,
		},
		{
			name:    "missing run func",
			spec:    JobSpec{Name: "cleanup", Schedule: "* * * * *"},
			wantErr: true,
		},
		{
			name:    "invalid overlap policy",
			spec:    JobSpec{Name: "cleanup", Schedule: "* * * * *", OverlapPolicy: "invalid", Run: validRun},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.spec.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() err=%v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}
