package udot

import (
	"testing"

	"github.com/stefanpenner/lcc-live/web/store"
	"github.com/stretchr/testify/assert"
)

func TestRoadsByCanyon_NoCrossCanyonLeakage(t *testing.T) {
	tests := []struct {
		name string
		road string
		want []string
	}{
		{
			name: "LCC upper SR-210",
			road: "SR-210 (White Pine to Alta) (EB)",
			want: []string{"LCC"},
		},
		{
			name: "LCC lower SR-210",
			road: "SR-210 (SR-209 Mouth of Little Cottonwood to White Pine) (WB)",
			want: []string{"LCC"},
		},
		{
			name: "Wasatch Blvd dual-signed SR-190/SR-210",
			road: "SR-190/SR-210 (I-215 to SR-209 Mouth of Little Cottonwood) (NB)",
			want: []string{"LCC", "BCC"},
		},
		{
			name: "BCC lower SR-190 mentioning SR-210 junction must not leak to LCC",
			road: "SR-190 (SR-210 Mouth of Big Cottonwood to Cardiff Fork) (EB)",
			want: []string{"BCC"},
		},
		{
			name: "BCC upper SR-190",
			road: "SR-190 (Cardiff Fork to Brighton) (WB)",
			want: []string{"BCC"},
		},
		{
			name: "Parleys lower I-80",
			road: "I-80 (I-15 Salt Lake to I-215 Mouth of Parley's) (EB)",
			want: []string{"Parleys"},
		},
		{
			name: "Parleys Summit I-80",
			road: "I-80 over Parley's Summit (I-215 Mouth of Parley's to SR-224 Kimball Junction) (WB)",
			want: []string{"Parleys"},
		},
		{
			name: "American Fork Alpine Loop",
			road: "SR-92 (Canyon Road Highland to Alpine Loop Closure Gate) (EB)",
			want: []string{"AFC"},
		},
		{
			name: "Provo Canyon US-189",
			road: "US-189 Provo Canyon (SR-52 Orem to SR-113 Charleston) (NB)",
			want: []string{"Provo"},
		},
		{
			name: "US-40 mentioning US-189 junction must not leak to Provo",
			road: "US-40 (US-189 Heber to SR-208 Pinion Ridge) (EB)",
			want: nil,
		},
		{
			name: "SR-92 Sundance mentioning Provo Canyon junction must not leak to Provo",
			road: "SR-92 (US-191 Provo Canyon to Aspen Grove) (NB)",
			want: nil,
		},
		{
			name: "AVBH SR-143 Parowan to Brian Head",
			road: "SR-143 (SR-274 Parowan to Brian Head) (NB)",
			want: []string{"AVBH"},
		},
		{
			name: "AVBH I-15 Anderson Junction north",
			road: "I-15 (SR-17 Anderson Junction to WA/RN County Line) (NB)",
			want: []string{"AVBH"},
		},
		{
			name: "AVBH I-15 through Cedar City",
			road: "I-15 through Cedar City (WA/RN County Line to Exit 71 Summit) (NB)",
			want: []string{"AVBH"},
		},
		{
			name: "I-15 Arizona Stateline to Anderson Junction is south of AVBH drive",
			road: "I-15 (Arizona Stateline to SR-17 Anderson Junction) (NB)",
			want: nil,
		},
		{
			name: "SR-56 mentioning I-15 Cedar City must not leak to AVBH",
			road: "SR-56 (I-15 Cedar City to Nevada Stateline) (EB)",
			want: nil,
		},
		{
			name: "SR-30 mentioning I-15 Cedar City must not leak to AVBH",
			road: "SR-30 over Minersville Pass (I-15 Cedar City to SR-21 Minersville) (NB)",
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grouped := RoadsByCanyon([]store.RoadCondition{{Id: 1, RoadwayName: tt.road}})
			var got []string
			for _, id := range []string{"LCC", "BCC", "Parleys", "AFC", "Provo", "AVBH"} {
				if len(grouped[id]) > 0 {
					got = append(got, id)
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}
