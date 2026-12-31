// STFix R capture for character OUTLINE draws (game outline VS output signature, as TexFx's own refill/outline PS:
// COLOR, TEXCOORD0..1, TEXCOORD3..8; the outline UV is TEXCOORD5.xy). Writes trmap R of the outline hull itself,
// depth EQUAL against the depth of the outline just drawn into the fakes (OD).
// TexFx cuts the outline where this R != 0 and refills those pixels; STFix fades them by this R instead.
Texture2D<float4> trmap : register(t69);

void main(float4 v0 : SV_Position0, float4 v1 : COLOR0, float3 v2 : TEXCOORD0, float4 v3 : TEXCOORD1,
          float4 v4 : TEXCOORD3, float4 v5 : TEXCOORD4, float4 v6 : TEXCOORD5, float4 v7 : TEXCOORD6,
          float4 v8 : TEXCOORD7, float4 v9 : TEXCOORD8, out float o0 : SV_Target0)
{
    uint w, h; trmap.GetDimensions(w, h);
    int2 tc = int2(frac(v6.xy) * float2(w, h));
    o0 = trmap.Load(int3(tc, 0)).x;
}
